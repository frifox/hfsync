package hfcache

import (
	"context"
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
	"time"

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

// Space describes a volume.
type Space struct {
	Free      int64 // available, including what macOS clears when it's needed
	Clearable int64 // the part of Free that macOS still has to clear
	Total     int64
}

var available = systemAvailable // replaced in tests

// FreeSpace describes the volume holding path, which need not exist yet.
func FreeSpace(path string) (Space, error) {
	for {
		var st unix.Statfs_t
		err := unix.Statfs(path, &st)
		if err == nil {
			now := int64(st.Bavail) * int64(st.Bsize)
			// 0 on disks where macOS clears nothing, such as exFAT ones.
			free := max(now, available(path))
			return Space{Free: free, Clearable: free - now, Total: int64(st.Blocks) * int64(st.Bsize)}, nil
		}
		parent := filepath.Dir(path)
		if !errors.Is(err, fs.ErrNotExist) || parent == path {
			return Space{}, err
		}
		path = parent
	}
}

var (
	clearPoll = 2 * time.Second
	clearWait = 10 * time.Minute
)

// WriteAll writes b with write, which continues where it left off. When the disk
// is full but macOS can clear space, which it does in the background, it waits
// for that. phase is what to report again afterwards.
func WriteAll(ctx context.Context, path string, b []byte, p Progress, phase string, write func([]byte) (int, error)) error {
	var since time.Time
	for {
		k, err := write(b)
		b = b[k:]
		if err == nil {
			if !since.IsZero() {
				p.Phase(phase)
			}
			return nil
		}
		if !errors.Is(err, syscall.ENOSPC) {
			return err
		}
		if k > 0 || since.IsZero() {
			since = time.Now()
		}
		if sp, e := FreeSpace(path); e != nil || sp.Clearable < 1<<20 || time.Since(since) > clearWait {
			return fmt.Errorf("the disk is full: %w", err)
		}
		p.Phase("waiting")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(clearPoll):
		}
	}
}

const spaceMargin = 1e9 // never fill a disk completely

func checkSpace(path string, need int64) error {
	sp, err := FreeSpace(path)
	if err != nil {
		return err
	}
	if need > 0 && need+spaceMargin > sp.Free {
		return fmt.Errorf("not enough space: needs %s plus %s to spare, but only %s is free", HumanSize(need), HumanSize(spaceMargin), HumanSize(sp.Free))
	}
	return nil
}

// checkLinks makes sure that the disk can hold a cache, whose files are links
// to their content. On Linux, exFAT and FAT disks can't. The folder must exist.
func checkLinks(folder string) error {
	name := filepath.Join(folder, "."+randHex()+".link")
	err := os.Symlink("x", name)
	if err == nil {
		return os.Remove(name)
	}
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOTSUP) {
		return errors.New("this disk's format doesn't support links between files, which models need on Linux (exFAT and FAT don't). Use a disk formatted as ext4, Btrfs or NTFS")
	}
	return err
}

// CheckFolder reports why a folder can't hold a cache, if so.
func CheckFolder(folder string) error { return checkLinks(folder) }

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
