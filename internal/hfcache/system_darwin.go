package hfcache

import (
	"os"

	"golang.org/x/sys/unix"
)

// uncached makes reading a file back read the disk, not memory.
func uncached(f *os.File) { unix.FcntlInt(f.Fd(), unix.F_NOCACHE, 1) }

// flush writes a file all the way to the disk.
func flush(f *os.File) error {
	if _, err := unix.FcntlInt(f.Fd(), unix.F_FULLFSYNC, 0); err != nil {
		return f.Sync()
	}
	return nil
}
