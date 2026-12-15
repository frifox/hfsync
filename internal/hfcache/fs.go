package hfcache

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// ErrBusy means another program holds the lock on a file we need.
var ErrBusy = errors.New("another app is using this model right now")

// isJunk matches files macOS scatters around, notably "._x" on exFAT.
func isJunk(name string) bool {
	return name == ".DS_Store" || strings.HasPrefix(name, "._")
}

// lockFile takes the same flock(2) lock as Python's filelock.
func lockFile(path string, wait bool) (func(), error) {
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	for {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o666)
		if err != nil {
			return nil, err
		}
		for {
			err = syscall.Flock(int(f.Fd()), how)
			if err != syscall.EINTR {
				break
			}
		}
		if err != nil {
			f.Close()
			if err == syscall.EWOULDBLOCK {
				return nil, ErrBusy
			}
			return nil, err
		}
		// The file may have been replaced while we waited for it.
		a, errA := f.Stat()
		b, errB := os.Stat(path)
		if errA == nil && errB == nil && os.SameFile(a, b) {
			return func() { f.Close() }, nil
		}
		f.Close()
	}
}

// newHasher returns the hash an etag is made of: SHA-256 for LFS files, git's
// blob SHA-1 for small ones, nil for anything else.
func newHasher(etag string, size int64) hash.Hash {
	switch {
	case hash64.MatchString(etag):
		return sha256.New()
	case len(etag) == 40:
		h := sha1.New()
		fmt.Fprintf(h, "blob %d\x00", size)
		return h
	}
	return nil
}

func sum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// FreeSpace returns the bytes available on the volume holding path, which need
// not exist yet.
func FreeSpace(path string) (free, total int64, err error) {
	for {
		var st unix.Statfs_t
		err = unix.Statfs(path, &st)
		if err == nil {
			return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize), nil
		}
		parent := filepath.Dir(path)
		if !errors.Is(err, fs.ErrNotExist) || parent == path {
			return 0, 0, err
		}
		path = parent
	}
}

const spaceMargin = 1 << 30 // never fill a disk completely

func checkSpace(path string, need int64) error {
	free, _, err := FreeSpace(path)
	if err != nil {
		return err
	}
	if need > 0 && need+spaceMargin > free {
		return fmt.Errorf("not enough space: needs %s, only %s free", HumanSize(need), HumanSize(free))
	}
	return nil
}

// HumanSize formats bytes the way Finder does (decimal units).
func HumanSize(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	f, i := float64(n)/1000, 0
	for f >= 1000 && i < 3 {
		f /= 1000
		i++
	}
	return fmt.Sprintf("%.1f %s", f, []string{"KB", "MB", "GB", "TB"}[i])
}
