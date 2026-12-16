package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	stallTimeout = 45 * time.Second
)

// Downloader fetches files in parallel ranges and resumes interrupted ones.
// Which ranges are complete is recorded in StateDir, outside the cache.
type Downloader struct {
	*Client
	StateDir string
}

type state struct {
	Path  string  `json:"path"`
	Size  int64   `json:"size"`
	Chunk int64   `json:"chunk"`
	Got   []int64 `json:"got"` // bytes complete at the start of each chunk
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
	return &s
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
		if err := d.chunks(ctx, f, fileURL(id, commit, w.Path), w, s, p); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
		p.Phase("verifying")
		err = hfcache.VerifyFile(ctx, partial, w)
		if err == nil || hfcache.IsCorrupt(err) {
			d.Forget(partial)
		}
		if hfcache.IsCorrupt(err) {
			os.Remove(partial)
			p.Bytes(-w.Size)
			return fmt.Errorf("%s: %w. It was discarded; try again", w.Path, err)
		}
		return err
	}
}

func (d *Downloader) chunks(ctx context.Context, f *os.File, u string, w hfcache.Want, s *state, p hfcache.Progress) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	todo := make(chan int, len(s.Got))
	for i, got := range s.Got {
		p.Bytes(got)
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
				from := start + s.Got[i]
				mu.Unlock()
				from, err := d.chunk(ctx, f, u, from, min(start+chunkSize, w.Size), w.Size, p)
				mu.Lock()
				s.Got[i] = from - start
				b, _ := json.Marshal(s)
				// Not worth failing for on a full disk: it's only for resuming.
				if saveErr := os.WriteFile(d.statePath(s.Path), b, 0o644); err == nil && !errors.Is(saveErr, syscall.ENOSPC) {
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
// returns how far it got.
func (d *Downloader) chunk(ctx context.Context, f *os.File, u string, from, to, size int64, p hfcache.Progress) (int64, error) {
	for attempt := 0; ; attempt++ {
		got, err := d.read(ctx, f, u, from, to, size, p)
		from += got
		if from == to {
			return from, nil
		}
		if ctx.Err() != nil {
			return from, ctx.Err()
		}
		var se *statusError
		if errors.As(err, &se) && se.code < 500 && se.code != 429 && se.code != 408 {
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

func (d *Downloader) read(ctx context.Context, f *os.File, u string, from, to, size int64, p hfcache.Progress) (int64, error) {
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
		k, err := body.Read(buf[:min(int64(len(buf)), to-from-got)])
		if k > 0 {
			stall.Stop() // writing may have to wait for space
			err := hfcache.WriteAll(ctx, f.Name(), buf[:k], p, "downloading", func(b []byte) (int, error) {
				n, err := f.WriteAt(b, from+got)
				got += int64(n)
				p.Bytes(int64(n))
				return n, err
			})
			if err != nil {
				return got, err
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
