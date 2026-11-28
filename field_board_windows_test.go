package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"usb-ssh/internal/mailbox"
)

func TestFieldBoardRoundTripAndReplay(t *testing.T) {
	server := httptest.NewUnstartedServer(nil)
	setup, managerConfig, fieldConfig, err := mailbox.NewPair("http://" + server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	managerKey, err := mailbox.DecodePublicKey(setup.ManagerKey)
	if err != nil {
		t.Fatal(err)
	}
	fieldKey, err := mailbox.DecodePublicKey(setup.FieldKey)
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = mailbox.NewHandler(setup.Pair, managerKey, fieldKey)
	server.Start()
	t.Cleanup(server.Close)
	manager, err := mailbox.OpenClient(managerConfig, "manager")
	if err != nil {
		t.Fatal(err)
	}
	fieldClient, err := mailbox.OpenClient(fieldConfig, "field")
	if err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(t.TempDir(), "seen.json")
	board := &fieldBoard{client: fieldClient, stateFile: stateFile, seen: map[string]int64{}}
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
	done := make(chan struct{})
	field := &fieldState{status: fieldStatus{Phase: "等待授权", EnrollURL: "never-published-enrollment"}, retry: make(chan struct{}, 1)}
	go func() { board.poll(ctx, field); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	statusTask, err := manager.Draft("status", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Publish(ctx, statusTask); err != nil {
		t.Fatal(err)
	}
	note, err := manager.Draft("note", "回报现场状态", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Publish(ctx, note); err != nil {
		t.Fatal(err)
	}
	for ctx.Err() == nil {
		messages, err := manager.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) != 0 && len(board.inbox()) != 0 {
			if messages[0].ReplyTo != statusTask.ID || messages[0].Text != "SSH 状态：等待授权" || board.inbox()[0] != note.Text {
				t.Fatalf("unexpected result or inbox: %#v %#v", messages, board.inbox())
			}
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatal("the signed status task did not round-trip before timeout")
	}
	data, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	reopened := &fieldBoard{stateFile: stateFile, seen: map[string]int64{}}
	if err := json.Unmarshal(data, &reopened.seen); err != nil {
		t.Fatal(err)
	}
	if fresh, err := reopened.claim(statusTask); err != nil || fresh {
		t.Fatalf("previous task became active after restart: %v, %v", fresh, err)
	}
}
