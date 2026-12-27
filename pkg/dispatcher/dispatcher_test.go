package dispatcher

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func waitFor(t *testing.T, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal(message)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRunAndStop(t *testing.T) {
	d := New(2, 2, nil)
	done := make(chan struct{})
	if err := d.Submit(1, func() error {
		close(done)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not run")
	}
	d.Stop()
	if err := d.Submit(2, func() error { return nil }); !errors.Is(err, ErrClosed) {
		t.Fatalf("Submit() after Stop = %v, want ErrClosed", err)
	}
}

func TestPerChatSerializationAndParallelChats(t *testing.T) {
	d := New(2, 4, nil)
	defer d.Stop()

	releaseFirst := make(chan struct{})
	firstStarted := make(chan struct{})
	if err := d.Submit(10, func() error {
		close(firstStarted)
		<-releaseFirst
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first job did not start")
	}

	if err := d.Submit(10, func() error { return nil }); !errors.Is(err, ErrBusy) {
		t.Fatalf("second job for same chat = %v, want ErrBusy", err)
	}

	otherDone := make(chan struct{})
	if err := d.Submit(20, func() error {
		close(otherDone)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-otherDone:
	case <-time.After(2 * time.Second):
		t.Fatal("job for another chat did not run in parallel")
	}

	close(releaseFirst)
	waitFor(t, func() bool {
		err := d.Submit(10, func() error { return nil })
		return err == nil
	}, "chat stayed busy after its job finished")
}

func TestQueueFull(t *testing.T) {
	d := New(1, 1, nil)
	release := make(chan struct{})
	started := make(chan struct{})
	if err := d.Submit(1, func() error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	<-started

	queuedDone := make(chan struct{})
	if err := d.Submit(2, func() error {
		close(queuedDone)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Submit(3, func() error { return nil }); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("Submit() when queue is full = %v, want ErrQueueFull", err)
	}
	close(release)
	d.Stop()
	select {
	case <-queuedDone:
	default:
		t.Fatal("queued job did not run before Stop returned")
	}
}

func TestPanicIsRecovered(t *testing.T) {
	errCh := make(chan error, 1)
	d := New(1, 1, func(err error) { errCh <- err })
	defer d.Stop()

	if err := d.Submit(1, func() error { panic("boom") }); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("onError got %v, want panic error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("panic was not reported to onError")
	}

	var calls atomic.Int32
	nextDone := make(chan struct{})
	if err := d.Submit(2, func() error {
		calls.Add(1)
		close(nextDone)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-nextDone:
	case <-time.After(2 * time.Second):
		t.Fatal("worker stopped after a recovered panic")
	}
	if calls.Load() != 1 {
		t.Fatalf("next job calls = %d, want 1", calls.Load())
	}
}

func TestStopDrainsQueuedJobs(t *testing.T) {
	d := New(1, 2, nil)
	release := make(chan struct{})
	started := make(chan struct{})
	if err := d.Submit(1, func() error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	<-started

	var queued atomic.Bool
	if err := d.Submit(2, func() error {
		queued.Store(true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	stopped := make(chan struct{})
	go func() {
		d.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
		t.Fatal("Stop returned before the running job completed")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return after jobs finished")
	}
	if !queued.Load() {
		t.Fatal("queued job was not drained before Stop returned")
	}
}
