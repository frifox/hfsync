package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"hfsync/internal/hfcache"
)

// Job is a download or copy shown under Activity.
type Job struct {
	ID   int    `json:"id"`
	Kind string `json:"kind"` // "download", "backup", "restore"
	// Backup is the destination: the backup disk rather than the local cache.
	Backup bool   `json:"backup"`
	Model  string `json:"model"`
	Label  string `json:"label"`
	State  string `json:"state"` // "queued", "running", "paused", "done", "failed"
	Phase  string `json:"phase"`
	File   string `json:"file"`
	Done   int64  `json:"done"`
	Total  int64  `json:"total"`
	Speed  int64  `json:"speed"` // bytes per second
	Error  string `json:"error"`
}

type job struct {
	Job
	paths  []string
	run    func(ctx context.Context, p hfcache.Progress) error
	tidy   func() // discards partial data; may be nil
	cancel context.CancelFunc
	remove bool // drop the job, and its partial data, once it has stopped

	lastDone int64
	lastTime time.Time
}

func (j *job) active() bool { return j.State == "queued" || j.State == "running" }

// queue runs one download and one copy at a time, in order.
type queue struct {
	mu     sync.Mutex
	jobs   []*job
	next   int
	busy   map[bool]bool // keyed by "is a download"
	awake  *exec.Cmd
	onDone func() // called without the lock after a job changed the disk
}

func newQueue(onDone func()) *queue {
	q := &queue{busy: map[bool]bool{}, onDone: onDone}
	go func() {
		for range time.Tick(400 * time.Millisecond) {
			q.tick()
		}
	}()
	return q
}

func (q *queue) tick() {
	q.mu.Lock()
	running := false
	now := time.Now()
	for _, j := range q.jobs {
		if j.State != "running" {
			continue
		}
		running = true
		if dt := now.Sub(j.lastTime).Seconds(); dt > 0.3 {
			v := max(0, float64(j.Done-j.lastDone)/dt)
			j.Speed = int64(float64(j.Speed)*0.8 + v*0.2)
			j.lastDone, j.lastTime = j.Done, now
		}
	}
	q.mu.Unlock()
	if running {
		q.emit()
	}
}

func (q *queue) list() []Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Job, len(q.jobs))
	for i, j := range q.jobs {
		out[i] = j.Job
	}
	return out
}

func (q *queue) emit() {
	if app := application.Get(); app != nil {
		app.Event.Emit("jobs", q.list())
	}
}

func (q *queue) add(j *job) {
	q.mu.Lock()
	for _, o := range q.jobs {
		if o.Kind == j.Kind && o.Backup == j.Backup && o.Model == j.Model && slices.Equal(o.paths, j.paths) && (o.active() || o.State == "paused") {
			q.mu.Unlock()
			q.resume(o.ID) // already there: no duplicate
			return
		}
	}
	q.next++
	j.ID, j.State = q.next, "queued"
	q.jobs = append(q.jobs, j)
	q.mu.Unlock()
	q.pump()
}

// pump starts whatever may start and keeps the Mac awake meanwhile.
func (q *queue) pump() {
	q.mu.Lock()
	for _, j := range q.jobs {
		dl := j.Kind == "download"
		if j.State != "queued" || q.busy[dl] || q.conflicts(j) {
			continue
		}
		q.busy[dl] = true
		ctx, cancel := context.WithCancel(context.Background())
		j.cancel = cancel
		j.State, j.Error, j.Done, j.Speed, j.lastDone, j.lastTime = "running", "", 0, 0, 0, time.Now()
		go q.work(ctx, j)
	}
	if busy := q.busy[true] || q.busy[false]; busy && q.awake == nil {
		cmd := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(pid))
		if cmd.Start() == nil {
			q.awake = cmd
		}
	} else if !busy && q.awake != nil {
		q.awake.Process.Kill()
		go q.awake.Wait()
		q.awake = nil
	}
	q.mu.Unlock()
	q.emit()
}

// conflicts reports whether another running job touches the same model.
func (q *queue) conflicts(j *job) bool {
	for _, o := range q.jobs {
		if o != j && o.State == "running" && o.Model == j.Model {
			return true
		}
	}
	return false
}

func (q *queue) work(ctx context.Context, j *job) {
	set := func(f func()) { q.mu.Lock(); f(); q.mu.Unlock() }
	err := j.run(ctx, hfcache.Progress{
		Bytes: func(n int64) { set(func() { j.Done += n }) },
		Phase: func(s string) { set(func() { j.Phase = s }) },
		File:  func(s string) { set(func() { j.File = s }) },
	})
	j.cancel()
	q.mu.Lock()
	j.Speed, j.Phase, j.File = 0, "", ""
	switch {
	case err == nil:
		j.State, j.Done = "done", j.Total
	case errors.Is(err, context.Canceled):
		j.State = "paused"
	default:
		j.State, j.Error = "failed", err.Error()
	}
	q.mu.Unlock()
	// Still marked busy here, so cleaning up can't race with a new job.
	q.mu.Lock()
	remove := j.remove
	q.mu.Unlock()
	if remove && err != nil && j.tidy != nil {
		j.tidy()
	}
	q.onDone()
	q.mu.Lock()
	if remove {
		q.drop(j)
	}
	q.busy[j.Kind == "download"] = false
	q.mu.Unlock()
	q.pump()
}

func (q *queue) drop(j *job) {
	q.jobs = slices.DeleteFunc(q.jobs, func(o *job) bool { return o == j })
}

func (q *queue) find(id int) *job {
	for _, j := range q.jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

func (q *queue) pause(id int) {
	q.mu.Lock()
	if j := q.find(id); j != nil {
		if j.State == "running" {
			j.cancel()
		} else if j.State == "queued" {
			j.State = "paused"
		}
	}
	q.mu.Unlock()
	q.emit()
}

func (q *queue) resume(id int) {
	q.mu.Lock()
	if j := q.find(id); j != nil && (j.State == "paused" || j.State == "failed") {
		j.State = "queued"
	}
	q.mu.Unlock()
	q.pump()
}

// cancelJob stops a job and forgets it, discarding partial data.
func (q *queue) cancelJob(id int) {
	q.mu.Lock()
	j := q.find(id)
	if j == nil {
		q.mu.Unlock()
		return
	}
	finished := j.State == "done"
	j.remove = true
	if j.State == "running" {
		j.cancel()
		q.mu.Unlock()
		return
	}
	q.drop(j)
	q.mu.Unlock()
	if !finished && j.tidy != nil {
		j.tidy()
		q.onDone()
	}
	q.emit()
}

// stopped returns the ids of a model's paused and failed downloads.
func (q *queue) stopped(model string) (ids []int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range q.jobs {
		if j.Model == model && j.Kind == "download" && (j.State == "paused" || j.State == "failed") {
			ids = append(ids, j.ID)
		}
	}
	return ids
}

func (q *queue) clearFinished() {
	q.mu.Lock()
	q.jobs = slices.DeleteFunc(q.jobs, func(j *job) bool { return j.State == "done" })
	q.mu.Unlock()
	q.emit()
}

func (q *queue) activeCount() (n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range q.jobs {
		if j.active() {
			n++
		}
	}
	return n
}

// unfinished counts jobs that are running or could be continued.
func (q *queue) unfinished() (n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range q.jobs {
		if j.State != "done" {
			n++
		}
	}
	return n
}

// whileIdle runs f only if no job touches the model, and keeps jobs for any
// model from starting until it returns.
func (q *queue) whileIdle(model string, f func() error) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range q.jobs {
		if j.Model == model && j.active() {
			return fmt.Errorf("%s is being transferred; pause or cancel that first", model)
		}
	}
	return f()
}
