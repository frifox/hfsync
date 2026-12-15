package main

import (
	"testing"

	"hfsync/internal/hfcache"
)

func TestVersionsPresence(t *testing.T) {
	f := func(path, etag string) hfcache.File { return hfcache.File{Path: path, ETag: etag, Size: 10} }
	m := func(fs ...hfcache.File) map[string]hfcache.File { return fileMap(&hfcache.Repo{Files: fs}) }
	files := []hfcache.Want{{Path: "m-Q4_K_M.gguf", Size: 10, ETag: "a"}, {Path: "m-Q8_0-00001-of-00002.gguf", Size: 10, ETag: "b"},
		{Path: "m-Q8_0-00002-of-00002.gguf", Size: 10, ETag: "c"}}
	check := func(name string, reference bool, local, backup map[string]hfcache.File, want string) {
		got := ""
		for _, v := range versions(files, local, backup, reference) {
			got += v.Label + ":" + v.Local.State + "/" + v.Backup.State + " "
		}
		if got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	l := m(f("m-Q4_K_M.gguf", "a"), f("m-Q8_0-00001-of-00002.gguf", "b"))
	check("library", false, l, m(f("m-Q4_K_M.gguf", "old")), "Q4_K_M:full/differs Q8_0:partial/none ")
	// Against the Hub, outdated files don't count as present.
	check("hub", true, l, m(f("m-Q4_K_M.gguf", "old")), "Q4_K_M:full/none Q8_0:partial/none ")

	// Only part 1 is known at all: the missing part must still be noticed.
	files = files[1:2]
	check("shards", false, l, m(), "Q8_0:partial/none ")
}

func TestVolumeGuards(t *testing.T) {
	if v := volumeOf("/Volumes/Models/apps/HFSync.app/Contents/MacOS/HFSync"); v != "/Volumes/Models" {
		t.Error(v)
	}
	if v := volumeOf("/Applications/HFSync.app"); v != "" {
		t.Error(v)
	}
	if mounted("/Volumes/No Such Disk/models") {
		t.Error("an absent disk counts as mounted")
	}
	home := t.TempDir()
	if _, err := cleanFolder(home, home); err == nil {
		t.Error("the local cache was accepted as backup")
	}
	if p, err := cleanFolder(home+"/hub", ""); err != nil || p != home {
		t.Errorf("hub folder: %q, %v", p, err) // its parent is the HF_HOME folder
	}
	for _, bad := range []string{"", "relative/path", home + "/missing", "/Volumes/No Such Disk/x"} {
		if _, err := cleanFolder(bad, ""); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestParentOf(t *testing.T) {
	for _, c := range []struct {
		tags             []string
		parent, relation string
	}{
		{[]string{"gguf", "base_model:Q/base", "base_model:quantized:Q/base"}, "Q/base", "quantized"},
		{[]string{"base_model:merge:a/x", "base_model:merge:b/y", "base_model:a/x"}, "a/x", "merge"},
		{[]string{"base_model:me/self", "base_model:finetune:me/self"}, "", ""},
		{[]string{"base_model:../evil"}, "", ""},
		{[]string{"gguf"}, "", ""},
	} {
		if p, r := parentOf("me/self", c.tags); p != c.parent || r != c.relation {
			t.Errorf("%v: %q %q", c.tags, p, r)
		}
	}
}
