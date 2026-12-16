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
	// Stopping is "pausing" or "cancelling" from the request until the transfer
	// has stopped, which can take a while on a slow disk.
	Stopping string `json:"stopping"`
	Phase    string `json:"phase"`
	File     string `json:"file"`
	Done     int64  `json:"done"`
	Total    int64  `json:"total"`
	Speed    int64  `json:"speed"` // bytes per second
	Error    string `json:"error"`
	// Retry counts the times it started again by itself. If RetryAt is set (in
	// Unix milliseconds), it's queued to do so then.
	Retry   int   `json:"retry"`
	RetryAt int64 `json:"retryAt"`
}

// retryDelay is the wait before the nth retry: 5 seconds at first, at most 60.
func retryDelay(n int) time.Duration {
	return min(5*time.Second<<min(n-1, 4), time.Minute)
}

// early reports whether a job still waits to be retried.
func (j *job) early() bool { return j.RetryAt > time.Now().UnixMilli() }

// JobFile is one file of a transfer.
type JobFile struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Done  int64  `json:"done"`
	State string `json:"state"` // "waiting", "active", "done", "failed"

	counted bool // Done is from this run
}

type job struct {
	Job
	files  []JobFile // in the order they are transferred
	paths  []string
	run    func(ctx context.Context, p hfcache.Progress) error
	tidy   func() // discards partial data; may be nil
	cancel context.CancelFunc
	remove bool // drop the job, and its partial data, once it has stopped

	lastDone int64
	lastTime time.Time
}

// rewind prepares the files for a run. What earlier ones got keeps showing
// until this one reports on a file, which starts with what it continues from.
func (j *job) rewind() {
	j.Done = 0
	for i := range j.files {
		f := &j.files[i]
		j.Done += f.Done
		f.counted = false
		if f.State = "waiting"; f.Done == f.Size {
			f.State = "done"
		}
	}
}

// start marks a file as the one being transferred, and the one before as done.
func (j *job) start(path string) {
	j.finish("done")
	for i := range j.files {
		if j.files[i].Path == path {
			j.files[i].State = "active"
		}
	}
	j.File = path
}

// finish ends the file being transferred, if there is one.
func (j *job) finish(state string) {
	if f := j.current(); f != nil {
		if f.State = state; state == "done" {
			j.Done += f.Size - f.Done
			f.Done = f.Size
		}
	}
}

func (j *job) current() *JobFile {
	for i := range j.files {
		if j.files[i].State == "active" {
			return &j.files[i]
		}
	}
	return nil
}

func (j *job) progress(n int64) {
	if f := j.current(); f != nil {
		if !f.counted {
			j.Done -= f.Done
			f.Done, f.counted = 0, true
		}
		f.Done += n
	}
	j.Done += n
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
	// retries tells how often a download that failed with err may start again by
	// itself; negative means without end. May be nil.
	retries func(err error) int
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
	running, due := false, false
	now := time.Now()
	for _, j := range q.jobs {
		if j.State == "queued" && j.RetryAt > 0 {
			running = true // to count down
			due = due || !j.early()
		}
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
	if due {
		q.pump()
	} else if running {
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

// files lists a job's files. They aren't part of Job, which is sent often.
func (q *queue) files(id int) []JobFile {
	q.mu.Lock()
	defer q.mu.Unlock()
	if j := q.find(id); j != nil {
		return slices.Clone(j.files)
	}
	return nil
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
	j.rewind()
	q.jobs = append(q.jobs, j)
	q.mu.Unlock()
	q.pump()
}

// pump starts whatever may start and keeps the Mac awake meanwhile.
func (q *queue) pump() {
	q.mu.Lock()
	for _, j := range q.jobs {
		dl := j.Kind == "download"
		if j.State != "queued" || q.busy[dl] || j.early() || q.conflicts(j) {
			continue
		}
		q.busy[dl] = true
		ctx, cancel := context.WithCancel(context.Background())
		j.cancel = cancel
		j.rewind()
		j.RetryAt = 0
		j.State, j.Error, j.Speed, j.lastDone, j.lastTime = "running", "", 0, j.Done, time.Now()
		go q.work(ctx, j)
	}
	waiting := slices.ContainsFunc(q.jobs, func(j *job) bool { return j.State == "queued" && j.RetryAt > 0 })
	if busy := q.busy[true] || q.busy[false] || waiting; busy && q.awake == nil {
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
		Bytes: func(n int64) { set(func() { j.progress(n) }) },
		Phase: func(s string) { set(func() { j.Phase = s }) },
		File:  func(s string) { set(func() { j.start(s) }) },
	})
	j.cancel()
	q.mu.Lock()
	j.Speed, j.Phase, j.File = 0, "", ""
	if !j.remove { // otherwise it goes away below
		j.Stopping = ""
	}
	switch {
	case err == nil:
		j.State, j.Done = "done", j.Total
		j.finish("done")
	case j.remove: // still "cancelling" while its partial data is deleted
	case errors.Is(err, context.Canceled):
		j.State = "paused"
		j.finish("waiting")
	default:
		j.State, j.Error = "failed", err.Error()
		j.finish("failed")
		if j.Kind == "download" && q.retries != nil {
			if n := q.retries(err); n < 0 || j.Retry < n {
				j.Retry++
				j.State, j.RetryAt = "queued", time.Now().Add(retryDelay(j.Retry)).UnixMilli()
			}
		}
	}
	q.mu.Unlock()
	// Still marked busy here, so cleaning up can't race with a new job.
	q.mu.Lock()
	remove := j.remove
	q.mu.Unlock()
	q.emit() // reading the library again takes a moment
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
			if j.Stopping == "" {
				j.Stopping = "pausing"
			}
			j.cancel()
		} else if j.State == "queued" {
			j.State, j.RetryAt, j.Retry, j.Error = "paused", 0, 0, ""
		}
	}
	q.mu.Unlock()
	q.emit()
}

func (q *queue) resume(id int) {
	q.mu.Lock()
	if j := q.find(id); j != nil && (j.State == "paused" || j.State == "failed" || j.State == "queued") {
		j.State, j.RetryAt, j.Retry = "queued", 0, 0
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
		j.Stopping = "cancelling"
		j.cancel()
		q.mu.Unlock()
		q.emit()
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
