package main

import "testing"

func TestVolumes(t *testing.T) {
	if v := volumeOf("/Volumes/Models/apps/HFSync.app/Contents/MacOS/HFSync"); v != "/Volumes/Models" {
		t.Error(v)
	}
	if v := volumeOf("/Applications/HFSync.app"); v != "" {
		t.Error(v)
	}
	if mounted("/Volumes/No Such Disk/models", "") {
		t.Error("an absent disk counts as mounted")
	}
}
