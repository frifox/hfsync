package hfcache

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// deletion is everything a delete will touch, worked out before it starts.
type deletion struct {
	whole   bool     // the entire model goes
	entries []string // snapshot files
	blobs   []string // repo blobs nothing else in the model uses
	shared  []string // shared payloads those blobs link to
	freed   int64
}

// planDelete works out the removal of some files of a model, or all of it when
// paths is nil. With a commit, only that revision's entries go. It fails,
// changing nothing, if the model can't be fully read.
func (r Root) planDelete(id, commit string, paths []string) (*deletion, error) {
	if err := ValidID(id); err != nil {
		return nil, err
	}
	byCommit, _, err := r.snapshotFiles(id)
	if err != nil {
		return nil, err
	}
	gone := map[string]bool{}
	for _, p := range paths {
		gone[p] = true
	}
	d := &deletion{whole: true}
	kept := map[string]bool{}
	candidates := map[string]bool{}
	for c, files := range byCommit {
		for _, f := range files {
			if paths != nil && (!gone[f.Path] || commit != "" && c != commit) {
				kept[f.ETag] = true
				d.whole = false
				continue
			}
			d.entries = append(d.entries, r.pointer(id, c, f.Path))
			if f.ETag == "" {
				d.freed += f.Size
			} else {
				candidates[f.ETag] = true
			}
		}
	}
	if paths != nil && len(d.entries) == 0 {
		return nil, errors.New("those files are no longer there")
	}
	blobsDir := filepath.Join(r.RepoDir(id), "blobs")
	entries, err := os.ReadDir(blobsDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	going := map[string]bool{} // in .refs form
	for _, e := range entries {
		if isJunk(e.Name()) || !d.whole && (!candidates[e.Name()] || kept[e.Name()]) {
			continue
		}
		blob := filepath.Join(blobsDir, e.Name())
		d.blobs = append(d.blobs, blob)
		going[dirName(id)+"/blobs/"+e.Name()] = true
		xet, err := r.storeTarget(blob)
		if err != nil {
			return nil, err
		}
		if xet != "" {
			d.shared = append(d.shared, xet)
		} else if st, err := os.Lstat(blob); err == nil && st.Mode().IsRegular() {
			d.freed += st.Size()
		}
	}
	if r.HasStore() {
		for _, xet := range d.shared {
			refs, ok := r.validRefs(xet)
			for ref := range refs {
				ok = ok && going[ref]
			}
			if st, err := os.Lstat(r.storePath(xet)); ok && err == nil {
				d.freed += st.Size()
			}
		}
	}
	return d, nil
}

// DeleteSize predicts the space a delete frees. Data other models share is not
// counted, since it stays.
func (r Root) DeleteSize(id string, paths []string) (int64, error) {
	d, err := r.planDelete(id, "", paths)
	if err != nil {
		return 0, err
	}
	return d.freed, nil
}

// Delete removes a model, or only the given files of it.
func (r Root) Delete(id string, paths []string) error {
	d, err := r.planDelete(id, "", paths)
	if err != nil {
		return err
	}
	return r.execute(id, d)
}

// DiscardUnfinished removes unfinished download data of a model that nobody is
// working on. paths are the files of the interrupted versions: those already
// completed for this commit go too, while copies in other revisions stay.
func (r Root) DiscardUnfinished(id, commit string, paths []string) error {
	repo, err := r.ScanRepo(id)
	if err != nil {
		return err
	}
	blobs := filepath.Join(r.RepoDir(id), "blobs")
	entries, err := os.ReadDir(blobs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		etag, _, _ := strings.Cut(e.Name(), ".")
		if strings.HasSuffix(e.Name(), ".incomplete") && slices.Contains(repo.Unfinished, etag) {
			if err := os.Remove(filepath.Join(blobs, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	byCommit, _, err := r.snapshotFiles(id)
	if err != nil {
		return err
	}
	var present []string
	for _, f := range byCommit[commit] {
		if slices.Contains(paths, f.Path) {
			present = append(present, f.Path)
		}
	}
	if len(present) > 0 {
		d, err := r.planDelete(id, commit, present)
		if err != nil {
			return err
		}
		if err := r.execute(id, d); err != nil {
			return err
		}
	}
	return r.DiscardPartials(id, nil) // drops the folder if nothing is left
}

func (r Root) execute(id string, d *deletion) error {
	// Refuse while another program is fetching any of it.
	locks := filepath.Join(r.Hub(), ".locks", dirName(id))
	names := make([]string, 0, len(d.blobs))
	for _, b := range d.blobs {
		names = append(names, strings.TrimSuffix(strings.TrimSuffix(filepath.Base(b), partialSuffix), ".incomplete"))
	}
	held := map[string]bool{}
	for _, n := range names {
		p := filepath.Join(locks, n+lockSuffix)
		if held[n] || !isRegular(p) {
			continue
		}
		unlock, err := lockFile(p, false)
		if err != nil {
			return err
		}
		defer unlock()
		held[n] = true
	}

	// References first, data last, so an interruption never leaves an entry
	// pointing at something already deleted.
	for _, e := range d.entries {
		if err := os.Remove(e); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if d.whole {
		for _, sub := range []string{"snapshots", "refs", ""} {
			if err := os.RemoveAll(filepath.Join(r.RepoDir(id), sub)); err != nil {
				return err
			}
		}
	} else {
		r.pruneSnapshots(id)
		for _, b := range d.blobs {
			if err := os.Remove(b); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	for _, xet := range d.shared {
		if _, err := r.sweepShared(xet); err != nil {
			return err
		}
	}
	return nil
}

// pruneSnapshots removes folders left empty, except the current revision's.
func (r Root) pruneSnapshots(id string) {
	base := filepath.Join(r.RepoDir(id), "snapshots")
	current := filepath.Join(base, r.readRef(id))
	var dirs []string
	filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && p != base && p != current {
			dirs = append(dirs, p)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		os.Remove(dirs[i]) // only succeeds when empty
	}
}
