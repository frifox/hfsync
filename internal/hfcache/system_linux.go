package hfcache

import (
	"os"

	"golang.org/x/sys/unix"
)

// systemAvailable returns 0: Linux doesn't clear files by itself.
func systemAvailable(string) int64 { return 0 }

// uncached does nothing: flush drops what is in memory.
func uncached(*os.File) {}

// flush writes a file all the way to the disk, and drops it from memory so that
// reading it back reads the disk.
func flush(f *os.File) error {
	if err := f.Sync(); err != nil {
		return err
	}
	unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
	return nil
}
