package main

import (
	"context"
	"testing"
	"time"
)

func TestFieldPiReopensIndependentlyOfSSH(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	field := &fieldState{status: fieldStatus{Phase: "已就绪"}, active: true}
	reopen := make(chan struct{})
	finished := make(chan struct{})
	type observedTerminal struct {
		exited  chan struct{}
		stopped chan struct{}
	}
	opened := make(chan observedTerminal, 2)
	go func() {
		defer close(finished)
		var previous *observedTerminal
		field.supervisePi(ctx, reopen, func() (*fieldPiTerminal, error) {
			if previous != nil {
				select {
				case <-previous.stopped:
				default:
					t.Error("Pi reopened before the previous terminal was stopped")
				}
			}
			terminal := observedTerminal{exited: make(chan struct{}), stopped: make(chan struct{})}
			previous = &terminal
			opened <- terminal
			return &fieldPiTerminal{exited: terminal.exited, close: func() { close(terminal.stopped) }}, nil
		})
	}()
	waitForOpen := func() observedTerminal {
		t.Helper()
		select {
		case terminal := <-opened:
			return terminal
		case <-ctx.Done():
			t.Fatal("Pi terminal did not open")
			return observedTerminal{}
		}
	}
	first := waitForOpen()
	select {
	case reopen <- struct{}{}:
	case <-ctx.Done():
		t.Fatal("Pi supervisor did not receive manual reopen request while running")
	}
	field.piTasks.poll()
	if err := field.queuePiTask("fixture still pending on close"); err != nil {
		t.Fatal(err)
	}
	close(first.exited)
	select {
	case <-first.stopped:
	case <-ctx.Done():
		t.Fatal("Pi supervisor did not notice the closed terminal")
	}
	select {
	case reopen <- struct{}{}:
	case <-ctx.Done():
		t.Fatal("Pi supervisor did not receive manual reopen request after exit")
	}
	second := waitForOpen()
	if err := field.queuePiTask("fixture before reopened Pi polls"); err == nil {
		t.Fatal("reopened Pi reused stale readiness from its previous process")
	}
	if pending := field.piTasks.poll(); pending != nil {
		t.Fatal("reopened Pi received a task from its previous process")
	}
	if phase := field.snapshot().Phase; phase != "SSH 会话中" {
		t.Fatalf("Pi restart changed SSH status to %q", phase)
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("Pi supervisor did not stop when the main app closed")
	}
	select {
	case <-second.stopped:
	default:
		t.Fatal("Pi terminal survived main app exit")
	}
}
