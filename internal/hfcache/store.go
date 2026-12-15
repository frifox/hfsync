package hfcache

// The cache-wide shared blob store, as implemented by huggingface_hub
// (utils/_shared_blobs.py). Payloads live once at hub/blobs/<xx>/<xet hash>;
// each repo's blobs/<etag> is a relative symlink to one. A "<hash>.refs" file
// lists those symlinks. It is a hint: entries are checked against the disk, and
// a missing or unreadable one means the payload is kept rather than deleted.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

const (
	storeDirName  = "blobs"
	storeMarker   = ".huggingface-shared-blobs"
	storeVersion  = "1\n"
	refsSuffix    = ".refs"
	lockSuffix    = ".lock"
	partialSuffix = ".hfsync.incomplete"
)

var (
	hash64  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	repoDir = regexp.MustCompile(`^(models|datasets|spaces|kernels|buckets)--.+$`)
	errNoMk = errors.New("hub/blobs exists but is not a Hugging Face shared store")
)

func randHex() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func isRegular(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

func isDir(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.IsDir()
}

func (r Root) storeDir() string { return filepath.Join(r.Hub(), storeDirName) }

func (r Root) storePath(xet string) string { return filepath.Join(r.storeDir(), xet[:2], xet) }

// HasStore reports whether hub/blobs is a store layout we understand.
func (r Root) HasStore() bool {
	marker := filepath.Join(r.storeDir(), storeMarker)
	if !isDir(r.storeDir()) || !isRegular(marker) {
		return false
	}
	b, err := os.ReadFile(marker)
	return err == nil && string(b) == storeVersion
}

func (r Root) ensureStore() error {
	if r.HasStore() {
		return nil
	}
	locks := filepath.Join(r.Hub(), ".locks")
	if err := os.MkdirAll(locks, 0o755); err != nil {
		return err
	}
	// Same lock as huggingface_hub, so both can't initialise it at once.
	unlock, err := lockFile(filepath.Join(locks, storeMarker+lockSuffix), true)
	if err != nil {
		return err
	}
	defer unlock()
	if r.HasStore() {
		return nil
	}
	if err := os.Mkdir(r.storeDir(), 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	entries, err := os.ReadDir(r.storeDir())
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !isJunk(e.Name()) {
			return errNoMk
		}
	}
	tmp := filepath.Join(r.storeDir(), storeMarker+"."+randHex()+".tmp")
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, []byte(storeVersion), 0o444); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(r.storeDir(), storeMarker))
}

// storeTarget returns the xet hash a repo blob links to, or "" when the blob is
// not a link into this root's shared store. The payload may be missing.
func (r Root) storeTarget(blob string) (string, error) {
	link, err := os.Readlink(blob)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EINVAL) {
			return "", nil // gone, or not a symlink
		}
		return "", err
	}
	if !filepath.IsAbs(link) {
		link = filepath.Join(filepath.Dir(blob), link)
	}
	rel, err := filepath.Rel(r.storeDir(), link)
	if err != nil {
		return "", nil
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 2 || !hash64.MatchString(parts[1]) || parts[0] != parts[1][:2] {
		return "", nil
	}
	return parts[1], nil
}

// relBlob is the form used in .refs files: models--o--n/blobs/<etag>.
func (r Root) relBlob(blob string) (string, error) {
	rel, err := filepath.Rel(r.Hub(), blob)
	if err != nil {
		return "", err
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 3 || !repoDir.MatchString(parts[0]) || parts[1] != "blobs" || strings.ContainsAny(rel, "\r\n") {
		return "", fmt.Errorf("not a repo blob: %s", rel)
	}
	return filepath.ToSlash(rel), nil
}

func (r Root) lockStore(xet string) (func(), error) {
	return lockFile(r.storePath(xet)+lockSuffix, true)
}

func (r Root) appendRef(xet, rel string) error {
	f, err := os.OpenFile(r.storePath(xet)+refsSuffix, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o666)
	if err != nil {
		return err
	}
	defer f.Close()
	f.Chmod(0o666)
	if _, err := f.WriteString(rel + "\n"); err != nil {
		return err
	}
	return f.Sync()
}

func (r Root) tempStoreLink(blob, xet string) (string, error) {
	target, err := filepath.Rel(filepath.Dir(blob), r.storePath(xet))
	if err != nil {
		return "", err
	}
	tmp := filepath.Join(filepath.Dir(blob), "."+filepath.Base(blob)+"."+randHex()+".shared")
	return tmp, os.Symlink(target, tmp)
}

// HasShared reports whether the store holds a usable payload for this hash.
func (r Root) HasShared(xet string, size int64) bool {
	if !hash64.MatchString(xet) || !r.HasStore() {
		return false
	}
	st, err := os.Lstat(r.storePath(xet))
	return err == nil && st.Mode().IsRegular() && st.Size() == size
}

// linkShared makes blob a link to an existing payload. It returns false when
// the store has none. The reference is recorded before the link appears.
func (r Root) linkShared(blob, xet string, size int64) (bool, error) {
	if !r.HasShared(xet, size) {
		return false, nil
	}
	rel, err := r.relBlob(blob)
	if err != nil {
		return false, err
	}
	unlock, err := r.lockStore(xet)
	if err != nil {
		return false, err
	}
	defer unlock()
	if !r.HasShared(xet, size) {
		return false, nil // collected while we waited
	}
	tmp, err := r.tempStoreLink(blob, xet)
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp)
	if err := r.appendRef(xet, rel); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, blob)
}

// publishShared moves a verified repo blob into the store and leaves a link.
// On failure the repo keeps its own regular file.
func (r Root) publishShared(blob, xet string, size int64) error {
	if !hash64.MatchString(xet) {
		return fmt.Errorf("invalid xet hash %q", xet)
	}
	rel, err := r.relBlob(blob)
	if err != nil {
		return err
	}
	if err := r.ensureStore(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.storePath(xet)), 0o755); err != nil {
		return err
	}
	unlock, err := r.lockStore(xet)
	if err != nil {
		return err
	}
	defer unlock()
	tmp, err := r.tempStoreLink(blob, xet)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := r.appendRef(xet, rel); err != nil {
		return err
	}
	moved := false
	if !r.HasShared(xet, size) {
		os.Chmod(blob, 0o444)
		if err := os.Rename(blob, r.storePath(xet)); err != nil {
			return err
		}
		moved = true
	}
	if err := os.Rename(tmp, blob); err != nil {
		if moved {
			return errors.Join(err, os.Rename(r.storePath(xet), blob))
		}
		return err
	}
	return nil
}

// validRefs returns the repo blobs that really link to xet. ok is false when
// that can't be established, in which case the payload must be kept.
// Beyond huggingface_hub's .refs check, every repo is scanned for links the
// file doesn't mention (left by other tools or copied folders).
func (r Root) validRefs(xet string) (refs map[string]bool, ok bool) {
	p := r.storePath(xet) + refsSuffix
	if !isRegular(p) {
		return nil, false
	}
	if _, err := os.ReadFile(p); err != nil {
		return nil, false
	}
	refs = map[string]bool{}
	repos, err := os.ReadDir(r.Hub())
	if err != nil {
		return nil, false
	}
	for _, d := range repos {
		if !d.IsDir() || !repoDir.MatchString(d.Name()) {
			continue
		}
		dir := filepath.Join(r.Hub(), d.Name(), "blobs")
		blobs, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false
		}
		for _, b := range blobs {
			if b.Type()&fs.ModeSymlink == 0 {
				continue
			}
			target, err := r.storeTarget(filepath.Join(dir, b.Name()))
			if err != nil {
				return nil, false
			}
			if target == xet {
				refs[d.Name()+"/blobs/"+b.Name()] = true
			}
		}
	}
	return refs, true
}

// sweepShared deletes a payload nothing links to any more and returns the bytes
// freed. If links remain, the .refs file is rewritten to list exactly those.
func (r Root) sweepShared(xet string) (int64, error) {
	if !r.HasStore() || !hash64.MatchString(xet) {
		return 0, nil
	}
	unlock, err := r.lockStore(xet)
	if err != nil {
		return 0, err
	}
	defer unlock()
	refs, ok := r.validRefs(xet)
	if !ok {
		return 0, nil
	}
	store := r.storePath(xet)
	if len(refs) > 0 {
		lines := make([]string, 0, len(refs))
		for l := range refs {
			lines = append(lines, l+"\n")
		}
		sort.Strings(lines)
		tmp := store + refsSuffix + "." + randHex() + ".tmp"
		defer os.Remove(tmp)
		if err := os.WriteFile(tmp, []byte(strings.Join(lines, "")), 0o666); err != nil {
			return 0, err
		}
		return 0, os.Rename(tmp, store+refsSuffix)
	}
	st, err := os.Lstat(store)
	if err != nil || !st.Mode().IsRegular() {
		return 0, nil
	}
	if err := os.Remove(store); err != nil {
		return 0, err
	}
	os.Remove(store + refsSuffix)
	return st.Size(), nil
}
