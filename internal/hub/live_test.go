package hub

// Live check against huggingface.co and Python's huggingface_hub, sharing one
// cache: HFSYNC_LIVE=<empty dir> go test ./internal/hub -run Live -v

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hfsync/internal/hfcache"
)

func python(t *testing.T, home, code string) string {
	t.Helper()
	cmd := exec.Command("uv", "run", "--no-project", "--with", "huggingface_hub", "python", "-c", code)
	cmd.Env = append(os.Environ(), "HF_HOME="+home, "HF_HUB_DISABLE_PROGRESS_BARS=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestLive(t *testing.T) {
	home := os.Getenv("HFSYNC_LIVE")
	if home == "" {
		t.Skip("HFSYNC_LIVE not set")
	}
	const id = "unsloth/bge-small-en-v1.5-GGUF"
	ctx := context.Background()
	root := hfcache.Root{Path: home}
	d := &Downloader{Client: New(""), StateDir: t.TempDir()}
	info, err := d.Info(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := d.Tree(ctx, id, info.Commit)
	if err != nil {
		t.Fatal(err)
	}
	var want hfcache.Want
	all := map[string]string{}
	for _, f := range tree {
		all[f.Path] = f.ETag
		if strings.HasSuffix(f.Path, ".gguf") && f.Size > want.Size {
			want = f
		}
	}
	if want.Xet == "" {
		t.Fatal("expected a xet-backed file")
	}
	get := func(ctx context.Context) (int64, error) {
		var n atomic.Int64
		err := root.Download(ctx, id, info.Commit, []hfcache.Want{want}, all, d.Fetch(id, info.Commit), hfcache.Progress{
			Bytes: func(k int64) { n.Add(k) }, Phase: func(string) {}, File: func(string) {}})
		return n.Load(), err
	}

	// Interrupt, then resume.
	short, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	n, err := get(short)
	cancel()
	t.Logf("interrupted after %s of %s: %v", hfcache.HumanSize(n), hfcache.HumanSize(want.Size), err)
	if n, err = get(ctx); err != nil || n != want.Size {
		t.Fatalf("resume: %d bytes accounted, want %d, err %v", n, want.Size, err)
	}

	store := filepath.Join(home, "hub", "blobs", want.Xet[:2], want.Xet)
	has := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if !has(store) {
		t.Fatal("not in the shared store")
	}
	// Python sees our file, downloads nothing for it, and cleans up our sharing.
	out := python(t, home, `
from huggingface_hub import hf_hub_download, scan_cache_dir
p = hf_hub_download("`+id+`", "`+want.Path+`", local_files_only=True)
r = hf_hub_download("`+id+`", "`+want.Path+`", dry_run=True)
c = scan_cache_dir(); repo = next(iter(c.repos))
print(open(p,"rb").read(4), r.will_download, len(c.warnings), repo.repo_id, repo.size_on_disk == `+strconv.FormatInt(want.Size, 10)+`)
c.delete_revisions(*[x.commit_hash for x in repo.revisions]).execute()`)
	t.Log("python:", out)
	if !strings.HasSuffix(out, "b'GGUF' False 0 "+id+" True") {
		t.Error("python disagrees about our cache")
	}
	if has(store) {
		t.Error("python could not collect our shared payload")
	}
	// And the other way round.
	t.Log("python:", python(t, home, `
from huggingface_hub import hf_hub_download
print(hf_hub_download("`+id+`", "`+want.Path+`"))`))
	if !has(store) {
		t.Log("note: python did not use the shared store here")
	}
	if n, err := root.DeleteSize(id, nil); err != nil || n != want.Size {
		t.Errorf("DeleteSize = %d, %v", n, err)
	}
	if err := root.Delete(id, nil); err != nil {
		t.Fatal(err)
	}
	if has(store) || has(root.RepoDir(id)) {
		t.Error("python's download not fully removed")
	}
}
