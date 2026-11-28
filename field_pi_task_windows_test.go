package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFieldPiTaskDelivery(t *testing.T) {
	field := &fieldState{retry: make(chan struct{}, 1)}
	handler := fieldHandler(field, nil, "private-token")
	request := func(method, data string, authorized bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/pi/task", strings.NewReader(data))
		if authorized {
			req.Header.Set("Authorization", "Bearer private-token")
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		return out
	}
	if got := request(http.MethodGet, "", false); got.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated poll returned %d", got.Code)
	}
	if err := field.queuePiTask("检查网络"); err == nil {
		t.Fatal("task accepted without a live Pi")
	}
	request(http.MethodGet, "", true)
	if err := field.queuePiTask("检查网络\n报告结果"); err != nil {
		t.Fatal(err)
	}
	if err := field.queuePiTask("另一条"); err == nil {
		t.Fatal("pending task was overwritten")
	}
	var task fieldPiTask
	got := request(http.MethodGet, "", true)
	if err := json.Unmarshal(got.Body.Bytes(), &task); err != nil || task.ID != 1 || task.Text != "检查网络\n报告结果" {
		t.Fatalf("unexpected task: %v, %v", task, err)
	}
	request(http.MethodPost, `{"id":2}`, true)
	if err := field.queuePiTask("另一条"); err == nil {
		t.Fatal("wrong receipt removed pending task")
	}
	if got := request(http.MethodPost, `{"id":1}`, true); got.Code != http.StatusNoContent {
		t.Fatalf("receipt returned %d", got.Code)
	}
	if err := field.queuePiTask("复查状态"); err != nil {
		t.Fatal(err)
	}
}

func TestFieldPiTaskReceiptSurvivesChildRestart(t *testing.T) {
	const startedID = "0123456789abcdef0123456789abcdef"
	const interruptedID = "123456789abcdef0123456789abcdef0"
	field := &fieldState{}
	queue := &field.piTasks
	queue.poll()
	if err := field.queuePiTaskWithID(startedID, "检查状态"); err != nil {
		t.Fatal(err)
	}
	if err := field.queuePiTaskWithID(startedID, "检查状态"); err != nil {
		t.Fatalf("same request should be idempotent: %v", err)
	}
	if err := field.queuePiTaskWithID(startedID, "不同任务"); err == nil {
		t.Fatal("reusing an ID accepted a different task")
	}
	queue.acknowledge(queue.poll().ID)
	if !strings.Contains(queue.receipt(startedID), "已接收") {
		t.Fatalf("missing start receipt: %s", queue.receipt(startedID))
	}
	if err := field.queuePiTaskWithID(interruptedID, "等待任务"); err != nil {
		t.Fatal(err)
	}
	queue.resetPiPoll()
	if queue.poll() != nil || !strings.Contains(queue.receipt(interruptedID), "未知") {
		t.Fatal("Pi exit replayed or lost the pending task receipt")
	}
	if err := field.queuePiTask("旧 Pi 的迟到轮询"); err == nil {
		t.Fatal("a stopped Pi was marked ready")
	}
	queue.resumePiPoll()
	queue.poll()
	if err := field.queuePiTaskWithID(interruptedID, "等待任务"); err != nil || queue.poll() != nil {
		t.Fatalf("an interrupted task was replayed: %v", err)
	}
}
