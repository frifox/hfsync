package main

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// volumes is where the folder dialog starts if there's nothing better.
func volumes() string { return "/Volumes" }

// volumeOf returns "/Volumes/X" for paths on an external volume.
func volumeOf(path string) string {
	parts := strings.Split(filepath.Clean(path), "/")
	if len(parts) >= 3 && parts[1] == "Volumes" {
		return "/Volumes/" + parts[2]
	}
	return ""
}

// diskOf is for systems where volumeOf can't tell every disk by its path.
func diskOf(path string) string { return "" }

func isMount(volume string) bool {
	var a, b syscall.Stat_t
	return syscall.Stat(volume, &a) == nil && syscall.Stat("/Volumes", &b) == nil && a.Dev != b.Dev
}

// keepAwake keeps the Mac from sleeping until stop is called or the app ends.
func keepAwake() (stop func()) {
	cmd := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(pid))
	if cmd.Start() != nil {
		return nil
	}
	return func() {
		cmd.Process.Kill()
		go cmd.Wait()
	}
}

// reveal shows a folder in Finder.
func reveal(folder string) error { return exec.Command("/usr/bin/open", "-R", folder).Run() }

func openURL(url string) error { return exec.Command("/usr/bin/open", url).Run() }
