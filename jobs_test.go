package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"hfsync/internal/hfcache"
	"hfsync/internal/hub"
)

func TestStoppingShows(t *testing.T) {
	release := make(chan struct{})
	tidied := make(chan struct{}, 1)
	q := newQueue(func() {})
	q.add(&job{
		Job: Job{Kind: "download", Model: "a/b"},
		run: func(ctx context.Context, p hfcache.Progress) error {
			<-ctx.Done()
			<-release // a slow disk
			return ctx.Err()
		},
		tidy: func() { tidied <- struct{}{}; <-release },
	})
	wait := func(what string, ok func([]Job) bool) {
		t.Helper()
		for range 200 {
			if ok(q.list()) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("%s: %+v", what, q.list())
	}
	is := func(state, stopping string) func([]Job) bool {
		return func(j []Job) bool { return len(j) == 1 && j[0].State == state && j[0].Stopping == stopping }
	}
	q.pause(1)
	wait("pausing", is("running", "pausing"))
	release <- struct{}{}
	wait("paused", is("paused", ""))
	q.resume(1)
	wait("resumed", is("running", ""))
	q.pause(1)
	q.cancelJob(1) // changed their mind
	wait("cancelling", is("running", "cancelling"))
	q.pause(1)
	wait("still cancelling", is("running", "cancelling"))
	release <- struct{}{}
	<-tidied
	wait("cancelling while deleting", is("running", "cancelling"))
	release <- struct{}{}
	wait("gone", func(j []Job) bool { return len(j) == 0 })
}

func TestResumeShowsSavedProgress(t *testing.T) {
	j := &job{files: []JobFile{{Path: "a", Size: 10, Done: 10}, {Path: "b", Size: 100, Done: 40}, {Path: "c", Size: 5}}}
	want := func(when string, done int64) {
		t.Helper()
		var sum int64
		for _, f := range j.files {
			sum += f.Done
		}
		if j.Done != done || sum != done {
			t.Fatalf("%s: total %d, files %d, want %d", when, j.Done, sum, done)
		}
	}
	j.rewind()
	want("before starting", 50)
	j.start("a")
	want("looking at a", 50)
	j.progress(10)
	j.start("b")
	want("at b", 50)
	j.progress(40)
	want("continuing b", 50)
	j.progress(20)
	want("more of b", 70)
	j.finish("waiting") // paused
	j.rewind()
	want("resumed", 70)
	j.start("b")
	j.progress(30) // some of it turned out to be gone
	want("less was saved", 40)
	j.start("c")
	want("b done", 110)
}

func TestRetries(t *testing.T) {
	if a, b, c := retryDelay(1), retryDelay(3), retryDelay(1000); a != 5*time.Second || b != 20*time.Second || c != time.Minute {
		t.Errorf("delays %v %v %v", a, b, c)
	}
	s := &Service{}
	s.cfg.Retries = -1
	if n := s.retries(hub.ErrDamaged); n != 3 {
		t.Errorf("damaged: %d", n)
	}
	if n := s.retries(errors.New("offline")); n != -1 {
		t.Errorf("offline: %d", n)
	}

	q := newQueue(func() {})
	q.retries = func(error) int { return 2 }
	var runs atomic.Int32
	q.add(&job{Job: Job{Kind: "download", Model: "a/b"}, run: func(context.Context, hfcache.Progress) error {
		runs.Add(1)
		return errors.New("offline")
	}})
	state := func(want string, retry int, waits bool) {
		t.Helper()
		var j Job
		for range 400 {
			if j = q.list()[0]; j.State == want && j.Retry == retry && (j.RetryAt > 0) == waits {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("got %+v, want %s, retry %d", j, want, retry)
	}
	skip := func() { // the wait
		q.mu.Lock()
		q.jobs[0].RetryAt = 1
		q.mu.Unlock()
	}
	state("queued", 1, true)
	time.Sleep(500 * time.Millisecond)
	if runs.Load() != 1 {
		t.Error("didn't wait before retrying")
	}
	skip()
	state("queued", 2, true)
	skip()
	state("failed", 2, false)
	if runs.Load() != 3 {
		t.Errorf("ran %d times, want 3", runs.Load())
	}
	q.resume(1) // by hand: starts counting again
	state("queued", 1, true)
	q.pause(1)
	time.Sleep(500 * time.Millisecond)
	state("paused", 0, false)
}
