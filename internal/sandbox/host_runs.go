package sandbox

import (
	"context"
	"sync"
)

// HostRuns tracks a worker's host sandbox runs in progress by request ID,
// so that the runtime withdrawing a request, the end of a turn or
// cancellation ends them. The zero value is ready to use.
type HostRuns struct {
	mu   sync.Mutex
	runs map[string]*hostRun
	work sync.WaitGroup
}

type hostRun struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// Go runs run in a new goroutine with a context that ctx, Cancel(id) and
// CancelAll end. run gets finish, which must be called once the outcome is
// known, also after the goroutine returned: until then the context stays
// live. finish stops tracking this run and reports whether its outcome
// still counts: nothing canceled, withdrew or replaced it before.
func (r *HostRuns) Go(ctx context.Context, id string, run func(ctx context.Context, finish func() bool)) {
	ctx, cancel := context.WithCancel(ctx)
	current := &hostRun{ctx, cancel}
	r.mu.Lock()
	if r.runs == nil {
		r.runs = make(map[string]*hostRun)
	}
	// A run of the same id still in progress would otherwise lose its
	// tracking and never be canceled.
	if previous, tracked := r.runs[id]; tracked {
		previous.cancel()
	}
	r.runs[id] = current
	r.mu.Unlock()

	r.work.Add(1)
	go func() {
		defer r.work.Done()
		run(ctx, func() bool { return r.finish(id, current) })
	}()
}

// finish stops tracking run, unless a later run of the same id replaced it.
func (r *HostRuns) finish(id string, run *hostRun) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runs[id] != run {
		run.cancel()
		return false
	}
	delete(r.runs, id)
	counts := run.ctx.Err() == nil
	run.cancel()
	return counts
}

// Cancel ends the run of id, if it is in progress; its outcome no longer
// counts.
func (r *HostRuns) Cancel(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, tracked := r.runs[id]; tracked {
		delete(r.runs, id)
		run.cancel()
	}
}

// CancelAll ends every run in progress.
func (r *HostRuns) CancelAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, run := range r.runs {
		delete(r.runs, id)
		run.cancel()
	}
}

// Wait waits until the goroutine of every run has returned.
func (r *HostRuns) Wait() {
	r.work.Wait()
}
