package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"hfsync/internal/hfcache"
)

const (
	connections  = 8
	chunkSize    = 32 << 20
	maxAttempts  = 6
	maxRepairs   = 3 // times a file is checked before giving up on the disk
	stallTimeout = 45 * time.Second
)

// ErrDamaged reports a file that keeps changing on the disk.
var ErrDamaged = errors.New("parts of it keep getting damaged on the disk, so check the disk and its cable. Resume to download only those parts again")

// Refused reports whether Hugging Face answered that it won't send a file, so
// that asking again doesn't help.
func Refused(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code < 500 && se.code != 429 && se.code != 408
}

// diskError is a failure to write, as opposed to one of the connection. Trying
// the same open file again doesn't help, for example after a disk was unplugged.
type diskError struct{ error }

func (e diskError) Unwrap() error { return e.error }

// Downloader fetches files in parallel ranges and resumes interrupted ones.
// Which ranges are complete is recorded in StateDir, outside the cache.
type Downloader struct {
	*Client
	StateDir string
	Limit    Limiter
}

type state struct {
	Path  string  `json:"path"`
	Size  int64   `json:"size"`
	Chunk int64   `json:"chunk"`
	Got   []int64 `json:"got"` // bytes complete at the start of each chunk
	// Sums are the chunks' SHA-256 as received, to find out which ones a disk
	// damaged: see sum. Chunks downloaded before there were any have none.
	Sums [][]byte `json:"sums"`
}

// statePath depends on the location, as the same file may be downloaded to two.
func (d *Downloader) statePath(partial string) string {
	h := sha256.Sum256([]byte(partial))
	return filepath.Join(d.StateDir, hex.EncodeToString(h[:16])+".json")
}

// Forget drops the resume information of an unfinished file.
func (d *Downloader) Forget(partial string) { os.Remove(d.statePath(partial)) }

func (d *Downloader) loadState(w hfcache.Want, partial string) *state {
	fresh := &state{Path: partial, Size: w.Size, Chunk: chunkSize, Got: make([]int64, (w.Size+chunkSize-1)/chunkSize)}
	fresh.Sums = make([][]byte, len(fresh.Got))
	b, err := os.ReadFile(d.statePath(partial))
	if err != nil {
		return fresh
	}
	var s state
	st, statErr := os.Stat(partial)
	if json.Unmarshal(b, &s) != nil || s.Path != partial || s.Size != w.Size || s.Chunk != chunkSize ||
		len(s.Got) != len(fresh.Got) || statErr != nil || st.Size() != w.Size {
		return fresh
	}
	if len(s.Sums) != len(s.Got) {
		s.Sums = fresh.Sums
	}
	return &s
}

func (s *state) done() (n int64) {
	for _, got := range s.Got {
		n += got
	}
	return n
}

// Saved returns how much of an unfinished file is there to continue from.
func (d *Downloader) Saved(w hfcache.Want, partial string) int64 {
	return d.loadState(w, partial).done()
}

// Fetch returns a function that downloads files of one model revision.
func (d *Downloader) Fetch(id, commit string) hfcache.FetchFunc {
	return func(ctx context.Context, w hfcache.Want, partial string, p hfcache.Progress) error {
		p.Phase("downloading")
		s := d.loadState(w, partial)
		f, err := os.OpenFile(partial, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := f.Truncate(w.Size); err != nil {
			return err
		}
		p.Bytes(s.done())
		for round := 1; ; round++ {
			if err := d.chunks(ctx, f, fileURL(id, commit, w.Path), w, s, p); err != nil {
				return err
			}
			if err := f.Sync(); err != nil {
				return err
			}
			p.Phase("verifying")
			err := hfcache.VerifyFile(ctx, partial, w)
			if err == nil {
				d.Forget(partial)
			}
			if !hfcache.IsCorrupt(err) {
				return err
			}
			// Connections detect damage themselves, so it's most likely the disk
			// that changed something. Get only those parts again.
			lost, scanErr := s.dropDamaged(ctx, f)
			if scanErr != nil {
				return scanErr
			}
			if lost == 0 {
				// The disk has what was sent. Either reading it went wrong just
				// now, or what was sent is wrong and there's nothing to keep.
				if err = hfcache.VerifyFile(ctx, partial, w); err != nil && !hfcache.IsCorrupt(err) {
					return err
				}
				d.Forget(partial)
				if err == nil {
					return nil
				}
				os.Remove(partial)
				p.Bytes(-w.Size)
				return fmt.Errorf("%s: %w. It was discarded; try again", w.Path, err)
			}
			p.Bytes(-lost)
			if err := d.saveState(s); err != nil {
				return err
			}
			log.Printf("%s: %d bytes were damaged on disk", w.Path, lost)
			if round == maxRepairs {
				return fmt.Errorf("%s: %w", w.Path, ErrDamaged)
			}
			p.Phase("repairing")
		}
	}
}

// dropDamaged marks the chunks that aren't on disk as they were received, or
// for which that isn't known, as not downloaded. It returns their size.
func (s *state) dropDamaged(ctx context.Context, f *os.File) (lost int64, err error) {
	for i, got := range s.Got {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		h := sha256.New()
		if _, err := io.Copy(h, io.NewSectionReader(f, int64(i)*s.Chunk, got)); err != nil {
			return 0, err
		}
		if !bytes.Equal(h.Sum(nil), s.Sums[i]) {
			lost += got
			s.Got[i], s.Sums[i] = 0, nil
		}
	}
	return lost, nil
}

func (d *Downloader) saveState(s *state) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(d.statePath(s.Path), b, 0o644)
}

// hasher continues the checksum of chunk i, or returns nil if its start was
// downloaded without one.
func (s *state) hasher(i int) hash.Hash {
	h := sha256.New()
	if s.Got[i] > 0 && h.(encoding.BinaryUnmarshaler).UnmarshalBinary(s.Sums[i]) != nil {
		return nil
	}
	return h
}

// sum is what to keep of a chunk's checksum: the result, or if the chunk isn't
// complete, what it takes to go on.
func sum(h hash.Hash, complete bool) []byte {
	if h == nil {
		return nil
	}
	if complete {
		return h.Sum(nil)
	}
	b, _ := h.(encoding.BinaryMarshaler).MarshalBinary()
	return b
}

func (d *Downloader) chunks(ctx context.Context, f *os.File, u string, w hfcache.Want, s *state, p hfcache.Progress) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	todo := make(chan int, len(s.Got))
	for i, got := range s.Got {
		if got < min(chunkSize, w.Size-int64(i)*chunkSize) {
			todo <- i
		}
	}
	close(todo)
	if err := os.MkdirAll(d.StateDir, 0o755); err != nil {
		return err
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range min(connections, len(todo)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range todo {
				if ctx.Err() != nil {
					return
				}
				start := int64(i) * chunkSize
				mu.Lock()
				from, h := start+s.Got[i], s.hasher(i)
				mu.Unlock()
				to := min(start+chunkSize, w.Size)
				from, err := d.chunk(ctx, f, u, from, to, w.Size, h, p)
				mu.Lock()
				s.Got[i], s.Sums[i] = from-start, sum(h, from == to)
				// Not worth failing for on a full disk: it's only for resuming.
				if saveErr := d.saveState(s); err == nil && !errors.Is(saveErr, syscall.ENOSPC) {
					err = saveErr
				}
				mu.Unlock()
				if err != nil {
					cancel(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

// chunk downloads [from, to), continuing where it stopped after an error. It
// returns how far it got. h, if any, receives what was written.
func (d *Downloader) chunk(ctx context.Context, f *os.File, u string, from, to, size int64, h hash.Hash, p hfcache.Progress) (int64, error) {
	for attempt := 0; ; attempt++ {
		got, err := d.read(ctx, f, u, from, to, size, h, p)
		from += got
		if from == to {
			return from, nil
		}
		if ctx.Err() != nil {
			return from, ctx.Err()
		}
		if Refused(err) || errors.As(err, new(diskError)) {
			return from, err
		}
		if got > 1<<20 {
			attempt = 0 // making progress
		}
		if attempt >= maxAttempts {
			return from, err
		}
		select {
		case <-ctx.Done():
			return from, ctx.Err()
		case <-time.After(time.Second << attempt):
		}
	}
}

func (d *Downloader) read(ctx context.Context, f *os.File, u string, from, to, size int64, h hash.Hash, p hfcache.Progress) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(stallTimeout+30*time.Second, cancel)
	defer stall.Stop()
	body, err := d.openRange(ctx, u, from, to, size)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	buf := make([]byte, 256<<10)
	var got int64
	for from+got < to {
		stall.Reset(stallTimeout)
		k, err := body.Read(buf[:min(int64(d.Limit.piece(len(buf))), to-from-got)])
		if k > 0 {
			stall.Stop() // writing may have to wait for space, and then for the limit
			err := hfcache.WriteAll(ctx, f.Name(), buf[:k], p, "downloading", func(b []byte) (int, error) {
				n, err := f.WriteAt(b, from+got)
				got += int64(n)
				if h != nil {
					h.Write(b[:n])
				}
				p.Bytes(int64(n))
				return n, err
			})
			if err != nil {
				return got, diskError{err}
			}
			if from+got < to {
				if err := d.Limit.wait(ctx, k); err != nil {
					return got, err
				}
			}
		}
		if err == io.EOF && from+got < to {
			return got, io.ErrUnexpectedEOF
		}
		if err != nil && err != io.EOF {
			return got, offline(err)
		}
	}
	return got, nil
}
