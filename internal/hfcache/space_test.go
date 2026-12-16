package hfcache

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFreeSpaceCountsClearable(t *testing.T) {
	defer func(f func(string) int64) { available = f }(available)
	dir := t.TempDir()
	available = func(string) int64 { return -1 }
	now, err := FreeSpace(dir + "/not/there/yet")
	must(t, err)
	if now.Clearable != 0 || now.Free <= 0 || now.Total < now.Free {
		t.Errorf("without an answer from macOS: %+v", now)
	}
	available = func(string) int64 { return now.Free + 5e9 }
	if sp, _ := FreeSpace(dir); sp.Clearable < 4e9 || sp.Free != now.Free+5e9 {
		t.Errorf("with 5 GB to clear: %+v", sp)
	}
}

func TestWriteAllWaitsForSpace(t *testing.T) {
	defer func(f func(string) int64, p, w time.Duration) { available, clearPoll, clearWait = f, p, w }(available, clearPoll, clearWait)
	clearPoll, clearWait = time.Millisecond, 50*time.Millisecond
	clearable := func(yes bool) {
		available = func(string) int64 {
			if yes {
				return 1 << 60
			}
			return -1
		}
	}
	full := &os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}
	run := func(ctx context.Context, fails int, err error) (string, []string, error) {
		var out strings.Builder
		var phases []string
		p := nop
		p.Phase = func(s string) { phases = append(phases, s) }
		got := WriteAll(ctx, t.TempDir(), []byte("weights"), p, "copying", func(b []byte) (int, error) {
			if fails > 0 {
				fails--
				out.Write(b[:1]) // a full disk may still take part of it
				return 1, err
			}
			return out.Write(b)
		})
		return out.String(), phases, got
	}

	clearable(true)
	if s, ph, err := run(context.Background(), 3, full); err != nil || s != "weights" || ph[0] != "waiting" || ph[len(ph)-1] != "copying" {
		t.Errorf("space was cleared: %q %v %v", s, ph, err)
	}
	if _, ph, err := run(context.Background(), 1, errors.New("broken")); err == nil || len(ph) != 0 {
		t.Errorf("other errors must not wait: %v %v", ph, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := run(ctx, 1, full); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled while waiting: %v", err)
	}
	never := WriteAll(context.Background(), t.TempDir(), []byte("x"), nop, "copying", func([]byte) (int, error) { return 0, full })
	if !errors.Is(never, syscall.ENOSPC) {
		t.Errorf("macOS never cleared it: %v", never)
	}
	clearable(false)
	if _, ph, err := run(context.Background(), 1, full); !errors.Is(err, syscall.ENOSPC) || len(ph) != 0 {
		t.Errorf("nothing to clear: %v %v", ph, err)
	}
}
