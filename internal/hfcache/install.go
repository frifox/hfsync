package hfcache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Want is a file that should be present in a cache.
type Want struct {
	Path string
	Size int64
	ETag string // content hash
	Xet  string // shared-store hash, "" if unknown
}

var (
	etagRe   = regexp.MustCompile(`^[\w-]+$`)
	commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func (w Want) check(commit string) error {
	if !filepath.IsLocal(filepath.FromSlash(w.Path)) || w.Path == "." {
		return fmt.Errorf("unsafe file name %q", w.Path)
	}
	if w.ETag != "" && !etagRe.MatchString(w.ETag) {
		return fmt.Errorf("unexpected content hash %q for %s", w.ETag, w.Path)
	}
	if !commitRe.MatchString(commit) {
		return fmt.Errorf("unexpected revision %q", commit)
	}
	return nil
}

func (r Root) blob(id, etag string) string { return filepath.Join(r.RepoDir(id), "blobs", etag) }

func (r Root) pointer(id, commit, path string) string {
	return filepath.Join(r.RepoDir(id), "snapshots", commit, filepath.FromSlash(path))
}

// PartialPath is where an unfinished transfer of a blob is kept.
func (r Root) PartialPath(id, etag string) string { return r.blob(id, etag) + partialSuffix }

func hasSize(path string, size int64) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Size() == size
}

// installed reports whether the file is already in place in this snapshot.
func (r Root) installed(id, commit string, w Want) bool {
	p := r.pointer(id, commit, w.Path)
	if !hasSize(p, w.Size) {
		return false
	}
	link, err := os.Readlink(p)
	return w.ETag == "" || err != nil || filepath.Base(link) == w.ETag
}

// Missing returns the files whose data this cache doesn't have in any form, so
// the ones that must really be transferred.
func (r Root) Missing(id, commit string, wants []Want) []Want {
	var out []Want
	for _, w := range wants {
		if !r.installed(id, commit, w) && (w.ETag == "" || !hasSize(r.blob(id, w.ETag), w.Size)) && !r.HasShared(w.Xet, w.Size) {
			out = append(out, w)
		}
	}
	return out
}

// Need returns the bytes that must be transferred for these files to be in a
// snapshot: without what the cache already has, shared with other models or not,
// and without the finished part of unfinished downloads.
func (r Root) Need(id, commit string, wants []Want) (n int64) {
	counted := map[string]bool{}
	for _, w := range r.Missing(id, commit, wants) {
		if w.ETag == "" || !counted[w.ETag] {
			counted[w.ETag] = true
			n += max(0, w.Size-allocated(r.PartialPath(id, w.ETag)))
		}
	}
	return n
}

// install makes one file available in a snapshot, reusing the repo's blob or a
// shared payload when possible. Otherwise fetch must write verified content to
// the given path. share says whether new content goes in the shared store.
func (r Root) install(ctx context.Context, id, commit string, w Want, share bool, fetch func(partial string) error) error {
	if err := w.check(commit); err != nil {
		return err
	}
	if r.installed(id, commit, w) {
		return nil
	}
	ptr := r.pointer(id, commit, w.Path)
	for _, d := range []string{filepath.Dir(ptr), filepath.Join(r.RepoDir(id), "blobs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if w.ETag == "" { // stored without blobs at the source: keep it that way
		partial := ptr + partialSuffix
		if err := fetch(partial); err != nil {
			os.Remove(partial)
			return err
		}
		return os.Rename(partial, ptr)
	}

	locks := filepath.Join(r.Hub(), ".locks", dirName(id))
	if err := os.MkdirAll(locks, 0o755); err != nil {
		return err
	}
	unlock, err := lockWait(ctx, filepath.Join(locks, w.ETag+lockSuffix))
	if err != nil {
		return err
	}
	defer unlock()

	blob := r.blob(id, w.ETag)
	if !hasSize(blob, w.Size) {
		ok := false
		if w.Xet != "" {
			// Failing to reuse is not fatal: the file is transferred instead.
			ok, _ = r.linkShared(blob, w.Xet, w.Size)
		}
		if !ok {
			partial := r.PartialPath(id, w.ETag)
			if err := fetch(partial); err != nil {
				return err
			}
			// Replaces a dangling link or damaged blob, never writing through it.
			if err := os.Rename(partial, blob); err != nil {
				return err
			}
			if share && w.Xet != "" {
				if err := r.publishShared(blob, w.Xet, w.Size); err != nil && !hasSize(blob, w.Size) {
					return err
				}
			}
		}
	}
	return linkPointer(ptr, blob)
}

func linkPointer(ptr, blob string) error {
	target, err := filepath.Rel(filepath.Dir(ptr), blob)
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(ptr), "."+randHex()+".link")
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, ptr)
}

func lockWait(ctx context.Context, path string) (func(), error) {
	for {
		unlock, err := lockFile(path, false)
		if !errors.Is(err, ErrBusy) {
			return unlock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// finish points refs/main at commit. Files of older snapshots that are
// unchanged in it are linked in too, so moving to a newer revision doesn't hide
// versions downloaded earlier from apps that only look at the current one.
func (r Root) finish(id, commit string, etags map[string]string) error {
	if !commitRe.MatchString(commit) {
		return fmt.Errorf("unexpected revision %q", commit)
	}
	if r.readRef(id) == commit {
		return nil
	}
	repo, err := r.ScanRepo(id)
	if err != nil {
		return err
	}
	for _, f := range repo.Files {
		if f.Commit == commit || f.Broken || f.ETag == "" || etags[f.Path] != f.ETag {
			continue
		}
		ptr := r.pointer(id, commit, f.Path)
		if _, err := os.Lstat(ptr); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(ptr), 0o755); err != nil {
			return err
		}
		if err := linkPointer(ptr, r.blob(id, f.ETag)); err != nil {
			return err
		}
	}
	return writeAtomic(filepath.Join(r.RepoDir(id), "refs", "main"), []byte(commit))
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + "." + randHex() + ".tmp"
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Progress receives the number of bytes handled since the last call.
type Progress struct {
	Bytes func(n int64)     // transferred (negative when work is discarded)
	Phase func(name string) // "copying", "downloading", "verifying", "repairing", "waiting" (for space)
	File  func(path string)
}

// Interrupted returns which of a revision's files have an unfinished download.
// Versions may share a file's content, but only the folder of the one being
// downloaded exists, as it's created first. After an update of the model
// neither does, and all that have the content are returned.
func (r Root) Interrupted(repo *Repo, id, commit string, files []Want) map[string]bool {
	all, started := map[string]bool{}, map[string]bool{}
	for _, w := range files {
		if w.ETag == "" || !slices.Contains(repo.Unfinished, w.ETag) {
			continue
		}
		all[w.Path] = true
		if isDir(filepath.Dir(r.pointer(id, commit, w.Path))) {
			started[w.Path] = true
		}
	}
	if len(started) > 0 {
		return started
	}
	return all
}

// FetchFunc downloads a file to partial and verifies it.
type FetchFunc func(ctx context.Context, w Want, partial string, p Progress) error

// Download brings files of a model into the cache. all maps every file of the
// revision to its content hash.
func (r Root) Download(ctx context.Context, id, commit string, wants []Want, all map[string]string, fetch FetchFunc, p Progress) error {
	if err := ValidID(id); err != nil {
		return err
	}
	if err := r.ready(r.Need(id, commit, wants)); err != nil {
		return err
	}
	for _, w := range wants {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.File(w.Path)
		fetched := false
		err := r.install(ctx, id, commit, w, true, func(partial string) error {
			fetched = true
			return fetch(ctx, w, partial, p)
		})
		if err != nil {
			return err
		}
		if !fetched {
			p.Bytes(w.Size)
		}
	}
	return r.finish(id, commit, all)
}

// ready checks, before anything is transferred, that the result will fit and
// can be stored.
func (r Root) ready(need int64) error {
	if err := checkSpace(r.Hub(), need); err != nil {
		return err
	}
	if err := os.MkdirAll(r.Hub(), 0o755); err != nil {
		return err
	}
	return checkLinks(r.Hub())
}

func allocated(path string) int64 {
	var st unix.Stat_t
	if unix.Stat(path, &st) != nil {
		return 0
	}
	return st.Blocks * 512
}

// Copy copies a model, or only the given files of it, from one cache to
// another. Every file is checked against its content hash after it has been
// read back from the destination disk.
func Copy(ctx context.Context, src, dst Root, id string, paths []string, p Progress) error {
	files, err := selectFiles(src, id, paths)
	if err != nil {
		return err
	}
	commits := map[string]map[string][2]string{}
	var need int64
	wants := make([]Want, len(files))
	for i, f := range files {
		if f.Broken {
			return fmt.Errorf("%s is damaged: its data is missing from the source", f.Path)
		}
		if _, ok := commits[f.Commit]; !ok {
			commits[f.Commit] = src.treeHashes(id, f.Commit)
		}
		wants[i] = Want{Path: f.Path, Size: f.Size, ETag: f.ETag, Xet: f.Xet}
		// A blob stored outside the source's shared store can still match a
		// payload the destination already shares.
		if t, ok := commits[f.Commit][f.Path]; ok && f.Xet == "" && f.ETag != "" && t[0] == f.ETag {
			wants[i].Xet = t[1]
		}
		need += sumSize(dst.Missing(id, f.Commit, wants[i:i+1]))
	}
	if err := dst.ready(need); err != nil {
		return err
	}
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.File(f.Path)
		fetched := false
		err := dst.install(ctx, id, f.Commit, wants[i], f.Xet != "", func(partial string) error {
			fetched = true
			err := copyVerified(ctx, src.pointer(id, f.Commit, f.Path), partial, f, p)
			if err != nil {
				os.Remove(partial)
			}
			return err
		})
		if err != nil {
			return fmt.Errorf("%s: %w", f.Path, err)
		}
		if !fetched {
			p.Bytes(f.Size)
		}
	}
	for c := range commits {
		// Saved file listings let huggingface_hub work offline.
		rel := filepath.Join("trees", c+".json")
		if b, err := os.ReadFile(filepath.Join(src.RepoDir(id), rel)); err == nil {
			if err := writeAtomic(filepath.Join(dst.RepoDir(id), rel), b); err != nil {
				return err
			}
		}
	}
	main := src.readRef(id)
	if _, ok := commits[main]; !ok {
		// Only files of older revisions were copied: keep dst's current one.
		if dst.readRef(id) != "" || len(files) == 0 {
			return nil
		}
		main = files[0].Commit
	}
	etags := map[string]string{}
	for path, t := range src.treeHashes(id, main) {
		etags[path] = t[0]
	}
	if all, err := src.ScanRepo(id); err == nil {
		for _, f := range all.Files {
			if f.Commit == main {
				etags[f.Path] = f.ETag
			}
		}
	}
	return dst.finish(id, main, etags)
}

// Holding returns where this cache keeps the content of a file, be it in this
// model or shared by another one, or "".
func (r Root) Holding(id string, w Want) string {
	if w.ETag != "" && etagRe.MatchString(w.ETag) && hasSize(r.blob(id, w.ETag), w.Size) {
		return r.blob(id, w.ETag)
	}
	if r.HasShared(w.Xet, w.Size) {
		return r.storePath(w.Xet)
	}
	return ""
}

// CopyFile copies a file's content from another cache to partial and verifies
// it. If that fails, nothing is left behind or counted as progress.
func CopyFile(ctx context.Context, from, partial string, w Want, p Progress) error {
	var n int64
	counted := p
	counted.Bytes = func(k int64) { n += k; p.Bytes(k) }
	err := copyVerified(ctx, from, partial, File{Path: w.Path, Size: w.Size, ETag: w.ETag}, counted)
	if err != nil {
		os.Remove(partial)
		p.Bytes(-n)
	}
	return err
}

func sumSize(ws []Want) (n int64) {
	for _, w := range ws {
		n += w.Size
	}
	return n
}

func selectFiles(r Root, id string, paths []string) ([]File, error) {
	repo, err := r.ScanRepo(id)
	if err != nil {
		return nil, err
	}
	if paths == nil {
		if len(repo.Files) == 0 {
			return nil, fmt.Errorf("%s is not in %s", id, r.Path)
		}
		return repo.Files, nil
	}
	byPath := map[string]File{}
	for _, f := range repo.Files {
		byPath[f.Path] = f
	}
	var out []File
	for _, p := range paths {
		f, ok := byPath[p]
		if !ok {
			return nil, fmt.Errorf("%s has no file %s in %s", id, p, r.Path)
		}
		out = append(out, f)
	}
	return out, nil
}

func copyVerified(ctx context.Context, from, to string, f File, p Progress) error {
	p.Phase("copying")
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	// Bypass the page cache so that verifying reads the disk, not memory.
	uncached(out)

	srcHash := newHasher(f.ETag, f.Size)
	if srcHash == nil {
		srcHash = newHasher(strings.Repeat("0", 64), 0)
	}
	patient := writer(func(b []byte) (int, error) {
		if err := WriteAll(ctx, to, b, p, "copying", out.Write); err != nil {
			return 0, err
		}
		return len(b), nil
	})
	if err := stream(ctx, io.MultiWriter(patient, srcHash), in, p.Bytes); err != nil {
		return err
	}
	if err := flush(out); err != nil {
		return err
	}
	want := sum(srcHash)
	if newHasher(f.ETag, f.Size) != nil && want != f.ETag {
		return errors.New("the source file is corrupted (its content doesn't match its hash)")
	}
	p.Phase("verifying")
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dstHash := newHasher(f.ETag, f.Size)
	if dstHash == nil {
		dstHash = newHasher(strings.Repeat("0", 64), 0)
	}
	if err := stream(ctx, dstHash, out, nil); err != nil {
		return err
	}
	if sum(dstHash) != want {
		return errors.New("the copy doesn't match the original; the disk may be failing")
	}
	return nil
}

type writer func([]byte) (int, error)

func (w writer) Write(b []byte) (int, error) { return w(b) }

func stream(ctx context.Context, w io.Writer, r io.Reader, n func(int64)) error {
	buf := make([]byte, 4<<20)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		k, err := r.Read(buf)
		if k > 0 {
			if _, err := w.Write(buf[:k]); err != nil {
				return err
			}
			if n != nil {
				n(int64(k))
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// VerifyFile checks a finished download against its content hash.
func VerifyFile(ctx context.Context, path string, w Want) error {
	h := newHasher(w.ETag, w.Size)
	if h == nil {
		return fmt.Errorf("can't verify %s: unknown hash type", w.Path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := stream(ctx, h, f, nil); err != nil {
		return err
	}
	if sum(h) != w.ETag {
		return errCorrupt
	}
	return nil
}

var errCorrupt = errors.New("the downloaded file doesn't match Hugging Face's checksum")

// IsCorrupt reports whether err came from a checksum mismatch.
func IsCorrupt(err error) bool { return errors.Is(err, errCorrupt) }

// DiscardPartials removes unfinished transfers of the given blobs. If nothing
// else of the model is cached, its folder goes too.
func (r Root) DiscardPartials(id string, etags []string) error {
	if err := ValidID(id); err != nil {
		return err
	}
	if !isDir(r.RepoDir(id)) {
		return nil
	}
	for _, e := range etags {
		if !etagRe.MatchString(e) {
			continue
		}
		if err := os.Remove(r.PartialPath(id, e)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	repo, err := r.ScanRepo(id)
	if err != nil || len(repo.Files) > 0 || repo.Size > 0 || repo.Partial > 0 {
		return err
	}
	return os.RemoveAll(r.RepoDir(id))
}
