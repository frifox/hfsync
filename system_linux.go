package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// volumes is where the folder dialog starts if there's nothing better.
func volumes() string {
	user := os.Getenv("USER")
	for _, d := range []string{"/run/media/" + user, "/media/" + user, "/mnt"} {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
	}
	return "/"
}

// volumeOf returns the mount point of a path where desktops mount external
// disks: /media/<user>/X or /run/media/<user>/X.
func volumeOf(path string) string {
	parts := strings.Split(filepath.Clean(path), "/")
	if len(parts) > 2 && parts[1] == "run" {
		parts = parts[1:]
	} else if len(parts) > 1 && parts[1] == "run" {
		return ""
	}
	if len(parts) < 4 || parts[1] != "media" {
		return ""
	}
	v := "/media/" + parts[2] + "/" + parts[3]
	if strings.HasPrefix(filepath.Clean(path), "/run/") {
		v = "/run" + v
	}
	return v
}

// diskOf returns the mount point of the disk that holds path now, or "" if
// that's the system's. Disks can be mounted anywhere, so this is remembered
// for a chosen folder, to notice when its disk is gone.
func diskOf(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	best := ""
	for _, m := range mountPoints() {
		if m != "/" && len(m) > len(best) && (path == m || strings.HasPrefix(path, m+"/")) {
			best = m
		}
	}
	return best
}

func isMount(volume string) bool {
	for _, m := range mountPoints() {
		if m == volume {
			return true
		}
	}
	return false
}

func mountPoints() (out []string) {
	b, _ := os.ReadFile("/proc/self/mountinfo")
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) > 4 {
			out = append(out, unescape(f[4]))
		}
	}
	return out
}

// unescape decodes the octal escapes, such as \040 for a space, in mountinfo.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// keepAwake keeps the computer from sleeping until stop is called or the app
// ends.
func keepAwake() (stop func()) {
	cmd := exec.Command("systemd-inhibit", "--what=idle:sleep", "--who=HFSync", "--why=Transferring models",
		"tail", "--pid="+strconv.Itoa(pid), "-f", "/dev/null")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // to stop both
	if cmd.Start() != nil {
		return nil
	}
	return func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		go cmd.Wait()
	}
}

// reveal shows a folder in the file manager.
func reveal(folder string) error { return open(folder) }

func openURL(url string) error { return open(url) }

func open(what string) error {
	cmd := exec.Command("xdg-open", what)
	if err := cmd.Start(); err != nil {
		return errors.New("can't open it: xdg-open is not installed")
	}
	go cmd.Wait() // some browsers keep it running
	return nil
}

// applyTheme only matters for what the system draws, which follows the system
// here; the interface does it by itself.
func applyTheme(string) {}
