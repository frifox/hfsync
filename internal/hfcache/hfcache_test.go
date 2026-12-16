package hfcache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	c1 = "1111111111111111111111111111111111111111"
	c2 = "2222222222222222222222222222222222222222"
)

var nop = Progress{Bytes: func(int64) {}, Phase: func(string) {}, File: func(string) {}}

func etag(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func xet(s string) string  { return etag("xet" + s) }

// testRoot honours HFSYNC_TEST_DIR so the suite can also run on exFAT.
func testRoot(t *testing.T) Root {
	t.Helper()
	if base := os.Getenv("HFSYNC_TEST_DIR"); base != "" {
		d, err := os.MkdirTemp(base, "t")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(d) })
		return Root{d}
	}
	return Root{t.TempDir()}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// get "downloads" files whose content is given, returning what was transferred.
func get(t *testing.T, r Root, id, commit string, files map[string]string, shared bool) (fetched []string) {
	t.Helper()
	var wants []Want
	all := map[string]string{}
	for p, body := range files {
		w := Want{Path: p, Size: int64(len(body)), ETag: etag(body)}
		if shared {
			w.Xet = xet(body)
		}
		wants = append(wants, w)
		all[p] = w.ETag
	}
	must(t, r.Download(context.Background(), id, commit, wants, all, func(_ context.Context, w Want, partial string, _ Progress) error {
		fetched = append(fetched, w.Path)
		return os.WriteFile(partial, []byte(files[w.Path]), 0o644)
	}, nop))
	return fetched
}

func read(r Root, id, commit, path string) string {
	b, err := os.ReadFile(r.pointer(id, commit, path))
	if err != nil {
		return "ERR " + err.Error()
	}
	return string(b)
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestSharedBlobLifecycle(t *testing.T) {
	r := testRoot(t)
	if n := get(t, r, "a/one", c1, map[string]string{"m.gguf": "weights", "x.json": "cfg"}, true); len(n) != 2 {
		t.Fatalf("fetched %v", n)
	}
	// Same content in another model: nothing is downloaded again.
	if n := r.Need("b/two", c1, []Want{{Path: "o", Size: 7, ETag: etag("weights"), Xet: xet("weights")}, {Path: "p", Size: 5, ETag: etag("other")}}); n != 5 {
		t.Errorf("Need = %d, want 5: shared data must not count", n)
	}
	if n := get(t, r, "b/two", c1, map[string]string{"other.gguf": "weights"}, true); len(n) != 0 {
		t.Fatalf("re-downloaded %v", n)
	}
	store := r.storePath(xet("weights"))
	if st, err := os.Lstat(store); err != nil || !st.Mode().IsRegular() {
		t.Fatal("payload not in the shared store")
	}
	if n, _ := r.DeleteSize("a/one", nil); n != 3 { // only "cfg"
		t.Errorf("DeleteSize = %d, want 3", n)
	}
	must(t, r.Delete("a/one", nil))
	if exists(r.RepoDir("a/one")) {
		t.Error("deleted model still there")
	}
	if got := read(r, "b/two", c1, "other.gguf"); got != "weights" {
		t.Fatalf("deleting one model broke another: %s", got)
	}
	if n, _ := r.DeleteSize("b/two", nil); n != 7 {
		t.Errorf("DeleteSize = %d, want 7", n)
	}
	must(t, r.Delete("b/two", nil))
	if exists(store) || exists(store+refsSuffix) {
		t.Error("unused payload was not collected")
	}
}

func TestSweepKeepsUnlistedAndUnknown(t *testing.T) {
	r := testRoot(t)
	get(t, r, "a/one", c1, map[string]string{"m": "weights"}, true)
	get(t, r, "b/two", c1, map[string]string{"m": "weights"}, true)
	refs := r.storePath(xet("weights")) + refsSuffix
	// A link the .refs file doesn't know about still protects the payload.
	must(t, os.WriteFile(refs, []byte("models--a--one/blobs/"+etag("weights")+"\n"), 0o666))
	must(t, r.Delete("a/one", nil))
	if got := read(r, "b/two", c1, "m"); got != "weights" {
		t.Fatalf("unlisted reference ignored: %s", got)
	}
	// Without a .refs file nothing is certain, so the payload stays.
	must(t, os.Remove(refs))
	must(t, r.Delete("b/two", nil))
	if !exists(r.storePath(xet("weights"))) {
		t.Error("payload deleted without reference information")
	}
}

func TestDeleteOneVersion(t *testing.T) {
	r := testRoot(t)
	get(t, r, "a/one", c1, map[string]string{"q4.gguf": "four", "q8.gguf": "eight", "copy.gguf": "four"}, false)
	must(t, r.Delete("a/one", []string{"q4.gguf"}))
	if got := read(r, "a/one", c1, "copy.gguf"); got != "four" {
		t.Fatalf("blob used by another file was deleted: %s", got)
	}
	must(t, r.Delete("a/one", []string{"copy.gguf"}))
	if exists(r.blob("a/one", etag("four"))) {
		t.Error("unused blob left behind")
	}
	if got := read(r, "a/one", c1, "q8.gguf"); got != "eight" {
		t.Error(got)
	}
	must(t, r.Delete("a/one", []string{"q8.gguf"}))
	if exists(r.RepoDir("a/one")) {
		t.Error("empty model left behind")
	}
}

func TestDeleteRefusesWhileLocked(t *testing.T) {
	r := testRoot(t)
	get(t, r, "a/one", c1, map[string]string{"m": "weights"}, false)
	unlock, err := lockFile(filepath.Join(r.Hub(), ".locks", dirName("a/one"), etag("weights")+lockSuffix), true)
	must(t, err)
	if err := r.Delete("a/one", nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if read(r, "a/one", c1, "m") != "weights" {
		t.Error("a refused delete changed something")
	}
	unlock()
	must(t, r.Delete("a/one", nil))
}

func TestNewRevisionKeepsUnchangedVersions(t *testing.T) {
	r := testRoot(t)
	get(t, r, "a/one", c1, map[string]string{"q4": "four", "q8": "eight"}, true)
	w := Want{Path: "q2", Size: 3, ETag: etag("two")}
	all := map[string]string{"q2": etag("two"), "q4": etag("four"), "q8": etag("eight, changed")}
	must(t, r.Download(context.Background(), "a/one", c2, []Want{w}, all, func(_ context.Context, _ Want, p string, _ Progress) error {
		return os.WriteFile(p, []byte("two"), 0o644)
	}, nop))
	if r.readRef("a/one") != c2 || read(r, "a/one", c2, "q4") != "four" {
		t.Error("unchanged file not available in the new revision")
	}
	if exists(r.pointer("a/one", c2, "q8")) || read(r, "a/one", c1, "q8") != "eight" {
		t.Error("changed file must stay in the old revision only")
	}
}

func TestCopyRebuildsSharing(t *testing.T) {
	src, dst := testRoot(t), testRoot(t)
	ctx := context.Background()
	get(t, src, "a/one", c1, map[string]string{"q4.gguf": "four", "sub/q8.gguf": "eight"}, true)
	get(t, src, "b/two", c1, map[string]string{"z": "four"}, true)
	must(t, Copy(ctx, src, dst, "a/one", []string{"q4.gguf"}, nop))
	if read(dst, "a/one", c1, "q4.gguf") != "four" || exists(dst.pointer("a/one", c1, "sub/q8.gguf")) {
		t.Fatal("wrong files copied")
	}
	copied := 0
	must(t, Copy(ctx, src, dst, "b/two", nil, Progress{Bytes: nop.Bytes, File: nop.File, Phase: func(string) { copied++ }}))
	if copied != 0 {
		t.Error("data the destination already shares was copied again")
	}
	must(t, Copy(ctx, src, dst, "a/one", nil, nop))
	if dst.readRef("a/one") != c1 || read(dst, "a/one", c1, "sub/q8.gguf") != "eight" {
		t.Error("full copy incomplete")
	}
	must(t, dst.Delete("a/one", nil))
	if read(dst, "b/two", c1, "z") != "four" {
		t.Error("sharing on the destination is unsafe")
	}
	if read(src, "a/one", c1, "q4.gguf") != "four" {
		t.Error("source changed")
	}
}

func TestCopyRepairsDanglingAndRejectsCorrupt(t *testing.T) {
	src, dst := testRoot(t), testRoot(t)
	ctx := context.Background()
	get(t, src, "a/one", c1, map[string]string{"m": "weights"}, false)
	// What a naive folder copy leaves: a link into a store that isn't there.
	b := dst.blob("a/one", etag("weights"))
	must(t, os.MkdirAll(filepath.Dir(b), 0o755))
	must(t, os.Symlink("../../blobs/"+xet("weights")[:2]+"/"+xet("weights"), b))
	must(t, Copy(ctx, src, dst, "a/one", nil, nop))
	if read(dst, "a/one", c1, "m") != "weights" {
		t.Error("dangling blob not repaired")
	}
	must(t, dst.Delete("a/one", nil))
	must(t, os.WriteFile(src.blob("a/one", etag("weights")), []byte("wEights"), 0o644))
	if err := Copy(ctx, src, dst, "a/one", nil, nop); err == nil || !strings.Contains(err.Error(), "corrupted") {
		t.Errorf("err = %v", err)
	}
	if exists(dst.blob("a/one", etag("weights"))) || dst.readRef("a/one") != "" {
		t.Error("corrupt data reached the destination")
	}
}

func TestRejectsUnsafeNames(t *testing.T) {
	r := testRoot(t)
	for _, id := range []string{"../x", "a/../b", "a/b/c", "", "/etc", "a--b/c", "a/.."} {
		if r.Delete(id, nil) == nil {
			t.Errorf("accepted %q", id)
		}
	}
	for _, p := range []string{"../evil", "/abs", "a/../../x"} {
		err := r.Download(context.Background(), "a/one", c1, []Want{{Path: p, Size: 1, ETag: etag("x")}}, nil, nil, nop)
		if err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Errorf("%q: %v", p, err)
		}
	}
}

func TestDiscardUnfinished(t *testing.T) {
	r := testRoot(t)
	// A complete old revision, then an interrupted download of a newer one.
	get(t, r, "a/one", c1, map[string]string{"m-1": "same", "m-2": "old"}, true)
	want := []Want{{Path: "m-1", Size: 4, ETag: etag("same")}, {Path: "new", Size: 3, ETag: etag("new")}, {Path: "m-2", Size: 7, ETag: etag("changed")}}
	err := r.Download(context.Background(), "a/one", c2, want, nil, func(_ context.Context, w Want, p string, _ Progress) error {
		must(t, os.WriteFile(p, []byte("new"), 0o644))
		if w.Path == "m-2" {
			return errors.New("connection lost")
		}
		return nil
	}, nop)
	if err == nil {
		t.Fatal("expected an interrupted download")
	}
	repo, err := r.ScanRepo("a/one")
	must(t, err)
	if len(repo.Unfinished) != 1 || repo.Unfinished[0] != etag("changed") || repo.Busy {
		t.Fatalf("unfinished = %v, busy = %v", repo.Unfinished, repo.Busy)
	}

	// While another program holds the lock it's a download, not a leftover.
	unlock, err := lockFile(filepath.Join(r.Hub(), ".locks", dirName("a/one"), etag("changed")+lockSuffix), true)
	must(t, err)
	if repo, _ = r.ScanRepo("a/one"); len(repo.Unfinished) != 0 || !repo.Busy {
		t.Error("an active download counts as interrupted")
	}
	must(t, r.DiscardUnfinished("a/one", c2, nil))
	if !exists(r.PartialPath("a/one", etag("changed"))) {
		t.Fatal("deleted data another program is downloading")
	}
	unlock()

	must(t, r.DiscardUnfinished("a/one", c2, []string{"m-1", "m-2", "new"}))
	if repo, _ = r.ScanRepo("a/one"); repo.Partial != 0 || exists(r.pointer("a/one", c2, "new")) || exists(r.blob("a/one", etag("new"))) {
		t.Error("unfinished download not fully removed")
	}
	if read(r, "a/one", c1, "m-1") != "same" || read(r, "a/one", c1, "m-2") != "old" || r.readRef("a/one") != c1 {
		t.Error("the complete older revision was damaged")
	}
}

func TestCopyFileFromOtherCache(t *testing.T) {
	src, dst := testRoot(t), testRoot(t)
	ctx := context.Background()
	get(t, src, "a/one", c1, map[string]string{"m": "weights"}, true)
	w := Want{Path: "x", Size: 7, ETag: etag("weights"), Xet: xet("weights")}
	if src.Holding("b/two", w) == "" || src.Holding("a/one", w) == "" {
		t.Fatal("content shared by another model not found")
	}
	if src.Holding("b/two", Want{Path: "x", Size: 8, ETag: etag("weights"), Xet: xet("weights")}) != "" {
		t.Error("wrong size accepted")
	}
	var n int64
	p := nop
	p.Bytes = func(k int64) { n += k }
	must(t, dst.Download(ctx, "b/two", c1, []Want{w}, nil, func(ctx context.Context, w Want, partial string, p Progress) error {
		return CopyFile(ctx, src.Holding("b/two", w), partial, w, p)
	}, p))
	if read(dst, "b/two", c1, "x") != "weights" || n != 7 {
		t.Errorf("copy incomplete, %d bytes counted", n)
	}

	// A damaged source must leave nothing behind, so a download can follow.
	bad := filepath.Join(t.TempDir(), "bad")
	must(t, os.WriteFile(bad, []byte("wEights"), 0o644))
	partial := bad + ".partial"
	n = 0
	if CopyFile(ctx, bad, partial, w, p) == nil || exists(partial) || n != 0 {
		t.Errorf("damaged source: leftover %v, %d bytes counted", exists(partial), n)
	}
}

func TestInterruptedSharedFile(t *testing.T) {
	r := Root{Path: t.TempDir()}
	etag := strings.Repeat("a", 64)
	repo := &Repo{Unfinished: []string{etag}}
	files := []Want{{Path: "Q4/x.gguf", ETag: etag}, {Path: "Q8/x.gguf", ETag: etag}, {Path: "Q4/y.gguf", ETag: strings.Repeat("b", 64)}}
	if got := r.Interrupted(repo, "a/b", "main", files); len(got) != 2 {
		t.Errorf("unknown version: %v", got)
	}
	if err := os.MkdirAll(filepath.Dir(r.pointer("a/b", "main", "Q4/x.gguf")), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := r.Interrupted(repo, "a/b", "main", files); len(got) != 1 || !got["Q4/x.gguf"] {
		t.Errorf("got %v, want only Q4/x.gguf", got)
	}
}
