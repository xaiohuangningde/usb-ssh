package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestSSHExecPiTaskUsesOnlyTheQueue(t *testing.T) {
	cases := []struct {
		name, command, forwarded string
		unavailable, fail        bool
		status                   int
	}{
		{name: "multiline", command: "pi-task\t检查 SSH\n,然后报告", forwarded: "检查 SSH\n,然后报告", status: 0},
		{name: "newline separator", command: "  pi-task\n检查 SSH", forwarded: "检查 SSH", status: 0},
		{name: "queue failure", command: "pi-task 检查 SSH", forwarded: "检查 SSH", fail: true, status: 1},
		{name: "no Pi", command: "pi-task 检查 SSH", unavailable: true, status: 1},
		{name: "bare keyword", command: "pi-task", status: 2},
		{name: "empty text", command: "pi-task\t \n", status: 2},
		{name: "invalid control", command: "pi-task 检查\x00SSH", status: 2},
		{name: "invalid UTF-8", command: "pi-task \xff", status: -1},
		{name: "oversized", command: "pi-task " + strings.Repeat("a", maxSSHCommandBytes), status: -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan *ssh.Request, 1)
			requests <- &ssh.Request{Type: "exec", Payload: ssh.Marshal(struct{ Command string }{tc.command})}
			close(requests)
			channel := &piTaskChannel{status: -1}
			var actual string
			submit := func(_ string, text string) error {
				if actual != "" {
					t.Fatal("task submitted more than once")
				}
				actual = text
				if tc.fail {
					return errors.New("queue rejected")
				}
				return nil
			}
			var tasks *sshPiTasks
			if !tc.unavailable {
				tasks = &sshPiTasks{submit: submit}
			}
			runSSHSession(t.Context(), channel, requests, tasks)
			if actual != tc.forwarded || channel.status != tc.status {
				t.Fatalf("SSH exec submitted %q with exit status %d, want %q and %d", actual, channel.status, tc.forwarded, tc.status)
			}
			if (tc.status == 0) != strings.Contains(channel.String(), "Pi 任务已排队") {
				t.Fatalf("unexpected response %q", channel.String())
			}
		})
	}
}

func TestSSHExecPiTaskReceiptLookup(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	field := &fieldState{}
	tasks := &sshPiTasks{submit: field.queuePiTaskWithID, receipt: field.piTasks.receipt}
	execute := func(command string, access *sshPiTasks) *piTaskChannel {
		requests := make(chan *ssh.Request, 1)
		requests <- &ssh.Request{Type: "exec", Payload: ssh.Marshal(struct{ Command string }{command})}
		close(requests)
		channel := &piTaskChannel{status: -1}
		runSSHSession(t.Context(), channel, requests, access)
		return channel
	}
	field.piTasks.poll()
	queued := execute("pi-task-id "+id+" 检查连接", tasks)
	if queued.status != 0 || !strings.Contains(queued.String(), "已排队") {
		t.Fatalf("unexpected submit reply: %d %s", queued.status, queued.String())
	}
	field.piTasks.acknowledge(field.piTasks.poll().ID)
	received := execute("pi-task-status "+id, tasks)
	if received.status != 0 || !strings.Contains(received.String(), "已接收") {
		t.Fatalf("unexpected receipt reply: %d %s", received.status, received.String())
	}
	rejected := execute("pi-task-status "+id, nil)
	if rejected.status != 1 || !strings.Contains(rejected.stderr.String(), "没有现场 Pi") {
		t.Fatalf("unexpected reply from a non-Pi session: %d %s", rejected.status, rejected.stderr.String())
	}
}

type piTaskChannel struct {
	bytes.Buffer
	stderr bytes.Buffer
	status int
}

func (*piTaskChannel) Close() error            { return nil }
func (*piTaskChannel) CloseWrite() error       { return nil }
func (c *piTaskChannel) Stderr() io.ReadWriter { return &c.stderr }

func (c *piTaskChannel) SendRequest(name string, _ bool, payload []byte) (bool, error) {
	var result struct{ Status uint32 }
	if name == "exit-status" && ssh.Unmarshal(payload, &result) == nil {
		c.status = int(result.Status)
	}
	return false, nil
}
