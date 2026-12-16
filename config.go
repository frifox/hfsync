package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"hfsync/internal/hfcache"
)

type config struct {
	Local  string `json:"local,omitempty"`  // chosen local cache; "" = the standard one
	Backup string `json:"backup,omitempty"` // chosen backup folder; "" = automatic
	Token  string `json:"token,omitempty"`
	Theme  string `json:"theme,omitempty"` // "light" or "dark"; "" = the system's
	// MaxSpeed limits downloads, in bytes per second; 0 = no limit.
	MaxSpeed int64 `json:"maxSpeed,omitempty"`
	// Retries is how often a failed download starts again by itself; -1 = until
	// it works.
	Retries int `json:"retries,omitempty"`
}

func configDir() (string, error) {
	d, err := os.UserConfigDir()
	return filepath.Join(d, "HFSync"), err
}

func loadConfig() (c config) {
	if d, err := configDir(); err == nil {
		if b, err := os.ReadFile(filepath.Join(d, "config.json")); err == nil {
			json.Unmarshal(b, &c)
		}
	}
	return c
}

func (c config) save() error {
	d, err := configDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(d, "config.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(d, "config.json"))
}

// systemToken finds the token other Hugging Face tools use.
func systemToken() string {
	if t := os.Getenv("HF_TOKEN"); t != "" {
		return t
	}
	home, _ := os.UserHomeDir()
	b, _ := os.ReadFile(filepath.Join(home, ".cache", "huggingface", "token"))
	return strings.TrimSpace(string(b))
}

// standardCache is where Hugging Face tools keep models on this Mac. HF_HOME is ignored on purpose:
// it may point at the backup disk, which would make both sides the same.
func standardCache() (string, error) {
	if p := os.Getenv("HFSYNC_LOCAL"); p != "" { // for testing
		return p, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".cache", "huggingface"), err
}

// volumeOf returns "/Volumes/X" for paths on an external volume.
func volumeOf(path string) string {
	parts := strings.Split(filepath.Clean(path), "/")
	if len(parts) >= 3 && parts[1] == "Volumes" {
		return "/Volumes/" + parts[2]
	}
	return ""
}

// appVolume is the external volume the app was started from, if any.
func appVolume() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return volumeOf(exe)
}

// mounted guards against writing into a leftover /Volumes folder on the
// startup disk while the real disk is unplugged.
func mounted(path string) bool {
	v := volumeOf(path)
	if v == "" {
		return true
	}
	var a, b syscall.Stat_t
	return syscall.Stat(v, &a) == nil && syscall.Stat("/Volumes", &b) == nil && a.Dev != b.Dev
}

// cleanFolder validates a folder entered as a model location. other is the
// location it must differ from.
func cleanFolder(path, other string) (string, error) {
	path = strings.TrimSpace(path)
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, rest)
	}
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return "", errors.New("choose a full folder path")
	}
	if filepath.Base(path) == "hub" {
		path = filepath.Dir(path) // the HF_HOME folder is wanted, not its hub/
	}
	if !mounted(path) {
		return "", fmt.Errorf("the disk for %s is not connected", path)
	}
	if other != "" && sameDir(path, other) {
		return "", errors.New("the local cache and the backup can't be the same folder")
	}
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s doesn't exist; create it first", path)
	}
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%s is not a folder", path)
	}
	return path, nil
}

func sameDir(a, b string) bool {
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	if errX == nil && errY == nil {
		return os.SameFile(x, y)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func location(path string) Location {
	l := Location{Path: path, Online: path != "" && mounted(path)}
	if path == "" {
		return l
	}
	if l.Online {
		var err error
		var sp hfcache.Space
		sp, err = hfcache.FreeSpace(path)
		l.Free, l.Clearable, l.Total = sp.Free, sp.Clearable, sp.Total
		l.Online = err == nil
	}
	return l
}
