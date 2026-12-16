package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hfsync/internal/hfcache"
)

// oneFile serves one file and counts the bytes that are read from it.
type oneFile struct {
	data   []byte
	served atomic.Int64
}

func (s *oneFile) RoundTrip(r *http.Request) (*http.Response, error) {
	w := &recorder{header: http.Header{}, code: 200}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(s.data))
	return &http.Response{StatusCode: w.code, Header: w.header, Request: r, Body: io.NopCloser(io.TeeReader(until{r.Context(), &w.body}, count{&s.served}))}, nil
}

type recorder struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) WriteHeader(c int)           { r.code = c }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }

// until stops a response when its request is cancelled, as a real one does.
type until struct {
	ctx context.Context
	io.Reader
}

func (u until) Read(b []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.Reader.Read(b)
}

type count struct{ n *atomic.Int64 }

func (c count) Write(b []byte) (int, error) { c.n.Add(int64(len(b))); return len(b), nil }

func TestFetchRepairsDamage(t *testing.T) {
	const size = 3*chunkSize + 12345
	srv := &oneFile{data: make([]byte, size)}
	rand.New(rand.NewSource(1)).Read(srv.data)
	h := sha256.Sum256(srv.data)
	want := hfcache.Want{Path: "a.gguf", Size: size, ETag: hex.EncodeToString(h[:])}
	damage := func(t *testing.T, path string, at int64) {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteAt([]byte("damaged"), at); err != nil {
			t.Fatal(err)
		}
	}
	// run downloads the file; check is called each time it's about to be verified.
	run := func(ctx context.Context, d *Downloader, w hfcache.Want, partial string, bytes func(int64), check func(n int)) (int64, error) {
		var done atomic.Int64
		n := 0
		err := d.Fetch("a/b", "main")(ctx, w, partial, hfcache.Progress{
			Bytes: func(k int64) { done.Add(k); bytes(k) },
			Phase: func(s string) {
				if s == "verifying" {
					n++
					check(n)
				}
			},
		})
		return done.Load(), err
	}
	setup := func(t *testing.T) (*Downloader, string) {
		srv.served.Store(0)
		dir := t.TempDir()
		return &Downloader{Client: &Client{http: &http.Client{Transport: srv}}, StateDir: filepath.Join(dir, "state")}, filepath.Join(dir, "partial")
	}
	none := func(int64) {}
	intact := func(t *testing.T, partial string, done int64, err error) {
		t.Helper()
		got, _ := os.ReadFile(partial)
		if err != nil || done != size || !bytes.Equal(got, srv.data) {
			t.Fatalf("err %v, progress %d of %d, same content %v", err, done, size, bytes.Equal(got, srv.data))
		}
	}

	t.Run("gets only the damaged part again", func(t *testing.T) {
		d, partial := setup(t)
		done, err := run(t.Context(), d, want, partial, none, func(n int) {
			if n == 1 {
				damage(t, partial, chunkSize+99)
			}
		})
		intact(t, partial, done, err)
		if got := srv.served.Load(); got != size+chunkSize {
			t.Errorf("transferred %d, want %d", got, size+chunkSize)
		}
	})

	t.Run("also after a pause inside a part", func(t *testing.T) {
		d, partial := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		var seen atomic.Int64
		if _, err := run(ctx, d, want, partial, func(k int64) {
			if seen.Add(k) > size/2 {
				cancel()
			}
		}, func(int) {}); !errors.Is(err, context.Canceled) {
			t.Fatalf("pausing: %v", err)
		}
		s := d.loadState(want, partial)
		broken := -1
		for i, got := range s.Got {
			if got > 0 && got < chunkSize && i < 3 {
				broken = i
			}
		}
		if broken < 0 {
			t.Fatal("no part was incomplete")
		}
		damage(t, partial, int64(broken)*chunkSize+7)
		srv.served.Store(0)
		var had int64
		for _, got := range s.Got {
			had += got
		}
		done, err := run(t.Context(), d, want, partial, none, func(int) {})
		intact(t, partial, done, err)
		if got := srv.served.Load(); got != size-had+chunkSize {
			t.Errorf("transferred %d, want %d", got, size-had+chunkSize)
		}
	})

	t.Run("keeps the good parts if the disk keeps failing", func(t *testing.T) {
		d, partial := setup(t)
		_, err := run(t.Context(), d, want, partial, none, func(int) { damage(t, partial, 5) })
		if err == nil || !strings.Contains(err.Error(), "check the disk") {
			t.Fatalf("got %v", err)
		}
		srv.served.Store(0)
		done, err := run(t.Context(), d, want, partial, none, func(int) {})
		intact(t, partial, done, err)
		if got := srv.served.Load(); got != chunkSize {
			t.Errorf("transferred %d, want %d", got, chunkSize)
		}
	})

	t.Run("fails at once when it can't write", func(t *testing.T) {
		d, partial := setup(t)
		f, err := os.Create(partial)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		_, err = d.read(ctx, f, fileURL("a/b", "main", "a.gguf"), 0, 1000, size, nil, hfcache.Progress{Phase: func(string) {}, Bytes: none})
		if !errors.As(err, new(diskError)) || !errors.Is(err, os.ErrClosed) {
			t.Fatalf("got %v", err)
		}
		if _, err = d.chunk(ctx, f, fileURL("a/b", "main", "a.gguf"), 0, 1000, size, nil, hfcache.Progress{Phase: func(string) {}, Bytes: none}); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("kept trying: %v", err)
		}
	})

	t.Run("discards what was sent wrong", func(t *testing.T) {
		d, partial := setup(t)
		w := want
		w.ETag = strings.Repeat("0", 64)
		done, err := run(t.Context(), d, w, partial, none, func(int) {})
		if !hfcache.IsCorrupt(err) || done != 0 {
			t.Fatalf("err %v, progress %d", err, done)
		}
		if _, err := os.Stat(partial); !os.IsNotExist(err) {
			t.Error("the file is still there")
		}
	})
}

func TestLimiter(t *testing.T) {
	var l Limiter
	run := func(total int) time.Duration {
		start := time.Now()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for left := total / 4; left > 0; {
					n := l.piece(min(left, 256<<10))
					if l.wait(t.Context(), n) != nil {
						return
					}
					left -= n
				}
			})
		}
		wg.Wait()
		return time.Since(start)
	}
	if d := run(1 << 30); d > 200*time.Millisecond {
		t.Errorf("no limit took %v", d)
	}
	l.Set(4 << 20)
	if d := run(2 << 20); d < 400*time.Millisecond || d > 900*time.Millisecond {
		t.Errorf("2 MB at 4 MB/s took %v", d)
	}
	l.Set(100_000)
	time.AfterFunc(100*time.Millisecond, func() { l.Set(0) })
	if d := run(8 << 20); d > time.Second {
		t.Errorf("removing the limit took effect after %v", d)
	}
}
