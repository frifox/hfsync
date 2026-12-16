package main

import "testing"

func TestVolumes(t *testing.T) {
	for path, want := range map[string]string{
		"/media/me/Disk/models":         "/media/me/Disk",
		"/run/media/me/My Disk/a/b":     "/run/media/me/My Disk",
		"/run/media/me/My Disk":         "/run/media/me/My Disk",
		"/media/me":                     "",
		"/run/user/1000/x":              "",
		"/run":                          "",
		"/home/me/.cache/huggingface":   "",
		"/mnt/disk/media/me/Disk/hello": "",
	} {
		if got := volumeOf(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	if got := unescape(`/media/me/My\040Disk\134`); got != `/media/me/My Disk\` {
		t.Errorf("unescape: %q", got)
	}
	if diskOf("/proc/self") != "/proc" || !isMount("/proc") || isMount("/proc/self") {
		t.Error("/proc isn't seen as mounted")
	}
	if !mounted("/proc/x", "/proc") || mounted("/nowhere/x", "/nowhere") {
		t.Error("a remembered disk isn't checked")
	}
}
