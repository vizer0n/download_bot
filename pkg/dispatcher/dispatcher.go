package dispatcher

import (
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
)

var (
	// ErrBusy means the same chat already has a queued or running job.
	ErrBusy = errors.New("dispatcher: chat already has a pending job")
	// ErrQueueFull means the bounded queue has no free slots.
	ErrQueueFull = errors.New("dispatcher: queue is full")
	// ErrClosed means the dispatcher is shutting down.
	ErrClosed = errors.New("dispatcher: closed")
)

type job struct {
	chatID int64
	run    func() error
}

// Dispatcher runs jobs on a fixed number of workers, at most one job per chat at a time.
type Dispatcher struct {
	jobs      chan job
	workers   int
	workersWG sync.WaitGroup
	jobsWG    sync.WaitGroup
	mu        sync.Mutex
	active    map[int64]struct{}
	closed    bool
	onError   func(error)
}

func New(workers, queueSize int, onError func(error)) *Dispatcher {
	if workers < 1 {
		workers = 1
	}
	if queueSize < 1 {
		queueSize = 1
	}
	d := &Dispatcher{
		jobs:    make(chan job, queueSize),
		workers: workers,
		active:  make(map[int64]struct{}),
		onError: onError,
	}
	for i := 0; i < workers; i++ {
		d.workersWG.Add(1)
		go d.worker()
	}
	return d
}

// Submit adds a job for chatID. A chat can have only one active or queued job.
func (d *Dispatcher) Submit(chatID int64, run func() error) error {
	if run == nil {
		return errors.New("dispatcher: nil job")
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}
	if _, ok := d.active[chatID]; ok {
		return ErrBusy
	}

	d.jobsWG.Add(1)
	select {
	case d.jobs <- job{chatID: chatID, run: run}:
		d.active[chatID] = struct{}{}
		return nil
	default:
		d.jobsWG.Done()
		return ErrQueueFull
	}
}

// Stop stops accepting jobs, drains the queue and waits for all workers.
func (d *Dispatcher) Stop() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	close(d.jobs)
	d.mu.Unlock()

	d.jobsWG.Wait()
	d.workersWG.Wait()
}

func (d *Dispatcher) worker() {
	defer d.workersWG.Done()
	for job := range d.jobs {
		d.execute(job)
	}
}

func (d *Dispatcher) execute(job job) {
	defer d.jobsWG.Done()
	defer func() {
		d.mu.Lock()
		delete(d.active, job.chatID)
		d.mu.Unlock()
	}()

	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("dispatcher: panic: %v\n%s", r, debug.Stack())
			}
		}()
		err = job.run()
	}()
	if err != nil && d.onError != nil {
		d.onError(err)
	}
}
