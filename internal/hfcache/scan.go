// Package hfcache reads and changes Hugging Face caches (HF_HOME folders)
// without breaking the files other programs or other models depend on.
package hfcache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Root is a folder usable as HF_HOME; models are in its hub/ subfolder.
type Root struct{ Path string }

func (r Root) Hub() string { return filepath.Join(r.Path, "hub") }

var repoID = regexp.MustCompile(`^[A-Za-z0-9][\w.-]*(/[A-Za-z0-9_][\w.-]*)?$`)

// ValidID guards every path built from a model name.
func ValidID(id string) error {
	if !repoID.MatchString(id) || strings.Contains(id, "..") || strings.Contains(id, "--") {
		return fmt.Errorf("invalid model name %q", id)
	}
	return nil
}

// RepoDir is the folder of a model in this cache.
func (r Root) RepoDir(id string) string { return filepath.Join(r.Hub(), dirName(id)) }

func dirName(id string) string { return "models--" + strings.ReplaceAll(id, "/", "--") }

// File is one file of a cached model.
type File struct {
	Path   string // path inside the model repo
	Size   int64
	ETag   string // blob name: the content hash; "" if stored without a blob
	Xet    string // shared-store hash, if the blob lives there
	Commit string // snapshot it was found in
	Broken bool   // its data is missing
}

// Repo is one cached model.
type Repo struct {
	ID      string
	Commit  string // refs/main
	Files   []File // newest version of each file, preferring refs/main
	Size    int64  // everything it references, shared files included
	Partial int64  // bytes of unfinished downloads
	// Unfinished holds the content hashes of unfinished downloads nobody is
	// working on; Busy means some program is downloading right now.
	Unfinished []string
	Busy       bool
}

// Scan lists the models in the cache and the bytes the whole cache occupies
// (shared files counted once).
func (r Root) Scan() ([]Repo, int64, error) {
	entries, err := os.ReadDir(r.Hub())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var repos []Repo
	var total int64
	for _, e := range entries {
		if !e.IsDir() || !repoDir.MatchString(e.Name()) {
			continue
		}
		total += regularBytes(filepath.Join(r.Hub(), e.Name()))
		name, ok := strings.CutPrefix(e.Name(), "models--")
		if !ok {
			continue
		}
		id := strings.ReplaceAll(name, "--", "/")
		if ValidID(id) != nil {
			continue
		}
		repo, err := r.ScanRepo(id)
		if err != nil {
			return nil, 0, err
		}
		if len(repo.Files) > 0 || repo.Partial > 0 {
			repos = append(repos, *repo)
		}
	}
	if r.HasStore() {
		total += regularBytes(r.storeDir())
	}
	return repos, total, nil
}

func regularBytes(dir string) (n int64) {
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if st, err := d.Info(); err == nil {
				n += min(st.Size(), allocated(p)) // unfinished downloads are sparse
			}
		}
		return nil
	})
	return n
}

func (r Root) readRef(id string) string {
	b, _ := os.ReadFile(filepath.Join(r.RepoDir(id), "refs", "main"))
	return strings.TrimSpace(string(b))
}

// snapshotFiles lists every file entry of every snapshot, one slice per commit.
func (r Root) snapshotFiles(id string) (map[string][]File, []string, error) {
	base := filepath.Join(r.RepoDir(id), "snapshots")
	dirs, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	type snap struct {
		commit string
		mod    int64
	}
	var order []snap
	out := map[string][]File{}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		commit := d.Name()
		st, err := d.Info()
		if err != nil {
			return nil, nil, err
		}
		order = append(order, snap{commit, st.ModTime().UnixNano()})
		root := filepath.Join(base, commit)
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || isJunk(d.Name()) {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			f := File{Path: filepath.ToSlash(rel), Commit: commit}
			if st, err := os.Stat(p); err == nil {
				f.Size = st.Size()
			} else if errors.Is(err, fs.ErrNotExist) {
				f.Broken = true
			} else {
				return err
			}
			if d.Type()&fs.ModeSymlink != 0 {
				link, err := os.Readlink(p)
				if err != nil {
					return err
				}
				if !filepath.IsAbs(link) {
					link = filepath.Join(filepath.Dir(p), link)
				}
				// Only the first hop: the repo blob, which may link to the store.
				if filepath.Dir(link) == filepath.Join(r.RepoDir(id), "blobs") {
					f.ETag = filepath.Base(link)
					if f.Xet, err = r.storeTarget(link); err != nil {
						return err
					}
				}
			}
			out[commit] = append(out[commit], f)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	main := r.readRef(id)
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if (a.commit == main) != (b.commit == main) {
			return a.commit == main
		}
		return a.mod > b.mod
	})
	commits := make([]string, len(order))
	for i, s := range order {
		commits[i] = s.commit
	}
	return out, commits, nil
}

// ScanRepo reads one model. A model that isn't cached has no files.
func (r Root) ScanRepo(id string) (*Repo, error) {
	if err := ValidID(id); err != nil {
		return nil, err
	}
	repo := &Repo{ID: id, Commit: r.readRef(id)}
	byCommit, commits, err := r.snapshotFiles(id)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, c := range commits {
		for _, f := range byCommit[c] {
			if !seen[f.Path] {
				seen[f.Path] = true
				repo.Files = append(repo.Files, f)
			}
			if f.ETag == "" {
				repo.Size += f.Size
			}
		}
	}
	sort.Slice(repo.Files, func(i, j int) bool { return repo.Files[i].Path < repo.Files[j].Path })
	blobs := filepath.Join(r.RepoDir(id), "blobs")
	entries, err := os.ReadDir(blobs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		if isJunk(e.Name()) {
			continue
		}
		st, err := os.Stat(filepath.Join(blobs, e.Name()))
		if err != nil {
			continue
		}
		if strings.HasSuffix(e.Name(), ".incomplete") {
			n := min(st.Size(), allocated(filepath.Join(blobs, e.Name())))
			repo.Partial += n
			etag, _, _ := strings.Cut(e.Name(), ".")
			if r.downloading(id, etag) {
				repo.Busy = true
			} else if n > 0 && !slices.Contains(repo.Unfinished, etag) {
				repo.Unfinished = append(repo.Unfinished, etag)
			}
		} else {
			repo.Size += st.Size()
		}
	}
	return repo, nil
}

// downloading reports whether some program holds the download lock of a blob.
func (r Root) downloading(id, etag string) bool {
	p := filepath.Join(r.Hub(), ".locks", dirName(id), etag+lockSuffix)
	if !isRegular(p) {
		return false
	}
	unlock, err := lockFile(p, false)
	if err == nil {
		unlock()
	}
	return errors.Is(err, ErrBusy)
}

// treeHashes reads the etag and xet hash of each file from huggingface_hub's
// saved listing of a commit, if there is one.
func (r Root) treeHashes(id, commit string) map[string][2]string {
	b, err := os.ReadFile(filepath.Join(r.RepoDir(id), "trees", commit+".json"))
	if err != nil {
		return nil
	}
	var t struct {
		Version int `json:"format_version"`
		Files   map[string]struct {
			Blob   string `json:"blob_id"`
			SHA256 string `json:"lfs_sha256"`
			Xet    string `json:"xet_hash"`
		} `json:"files"`
	}
	if json.Unmarshal(b, &t) != nil || t.Version != 1 {
		return nil
	}
	out := make(map[string][2]string, len(t.Files))
	for p, f := range t.Files {
		etag := f.SHA256
		if etag == "" {
			etag = f.Blob
		}
		out[p] = [2]string{etag, f.Xet}
	}
	return out
}
