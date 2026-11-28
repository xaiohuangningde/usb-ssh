package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFieldPiTerminalPromptFile(t *testing.T) {
	for _, variant := range []struct {
		name  string
		board bool
		tools string
	}{
		{"ssh", false, "ssh_status,ssh_network_check,ssh_retry"},
		{"mail", true, "ssh_status,ssh_network_check,ssh_retry,board_inbox,board_send"},
	} {
		t.Run(variant.name, func(t *testing.T) {
			pi := &piRunner{stateDir: t.TempDir()}
			args, err := pi.terminalArgs(variant.board)
			if err != nil {
				t.Fatal(err)
			}
			promptIndex, toolsIndex := slices.Index(args, "--system-prompt"), slices.Index(args, "--tools")
			if promptIndex < 0 || promptIndex+1 >= len(args) || toolsIndex < 0 || toolsIndex+1 >= len(args) {
				t.Fatal("terminal arguments missing prompt or tools")
			}
			promptPath := args[promptIndex+1]
			if filepath.Dir(promptPath) != pi.stateDir || strings.ContainsAny(promptPath, "\r\n") {
				t.Fatal("the command line must contain a prompt path")
			}
			prompt, err := os.ReadFile(promptPath)
			if err != nil {
				t.Fatal(err)
			}
			if args[toolsIndex+1] != variant.tools || strings.Contains(string(prompt), "board_inbox") != variant.board {
				t.Fatal("the prompt and enabled tools do not match the terminal mode")
			}
		})
	}
}

func TestFieldDiagnosticsPrivacy(t *testing.T) {
	field := &fieldState{status: fieldStatus{
		Phase: "等待授权", EnrollURL: "https://login.tailscale.com/a/private-enrollment",
		SSHCommand: "private-command", Fingerprint: "private-fingerprint",
	}}
	handler := fieldHandler(field, nil, "local-token")
	request := httptest.NewRequest("GET", "/diagnostics", nil)
	unauthenticated := httptest.NewRecorder()
	handler.ServeHTTP(unauthenticated, request)
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", unauthenticated.Code)
	}
	request.Header.Set("Authorization", "Bearer local-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	body := response.Body.String()
	if response.Code != http.StatusOK || strings.Contains(body, "private-") || !strings.Contains(body, `"authorization_pending":true`) {
		t.Fatalf("unexpected diagnostics status/data: %d %s", response.Code, body)
	}
}

func TestFieldRetryProtectsActiveSessionsAndEnrollment(t *testing.T) {
	field := &fieldState{retry: make(chan struct{}, 1)}
	routes := fieldHandler(field, nil, "test-token")
	request := func() string {
		input := httptest.NewRequest("POST", "/reconnect", nil)
		input.Header.Set("Authorization", "Bearer test-token")
		output := httptest.NewRecorder()
		routes.ServeHTTP(output, input)
		return output.Body.String()
	}
	for _, phase := range []string{"等待授权", "等待审批", "已就绪"} {
		field.status.Phase = phase
		request()
		if len(field.retry) != 0 {
			t.Fatalf("retry interrupted phase %q", phase)
		}
	}
	field.status.Phase = "连接中"
	field.session(true)
	request()
	if len(field.retry) != 0 {
		t.Fatal("retry interrupted an active SSH session")
	}
	field.session(false)
	if got := request(); !strings.Contains(got, "已请求重连") || len(field.retry) != 1 {
		t.Fatalf("retry was not submitted: %s", got)
	}
	<-field.retry
	if got := request(); !strings.Contains(got, "刚执行过重连") || len(field.retry) != 0 {
		t.Fatalf("retry cooldown was not enforced: %s", got)
	}
}

func TestPackagedPiUsesGLMAndDiagnostics(t *testing.T) {
	dir := os.Getenv("USB_SSH_ASSISTANT_TEST_ROOT")
	if dir == "" {
		t.Skip("set USB_SSH_ASSISTANT_TEST_ROOT to the personal package staging directory")
	}
	field := &fieldState{status: fieldStatus{Phase: "联调等待设备批准", EnrollURL: "https://login.tailscale.com/a/test-not-sent"}}
	const token = "test-window-token"
	var calls atomic.Int32
	handler := httptest.NewUnstartedServer(nil)
	runner, err := newPiRunner(dir, "http://"+handler.Listener.Addr().String(), token)
	if err != nil {
		handler.Close()
		t.Fatal(err)
	}
	defer runner.close()
	routes := fieldHandler(field, runner, token)
	handler.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/diagnostics" {
			calls.Add(1)
		}
		routes.ServeHTTP(w, r)
	})
	handler.Start()
	defer handler.Close()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, handler.URL+"/chat", strings.NewReader(`{"message":"请先用 ssh_status 工具读取状态，只回复工具返回的 ssh_state 原文。"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := handler.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result fieldReply
	if err := json.NewDecoder(io.LimitReader(response.Body, 32768)).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.Error != "" || calls.Load() == 0 || !strings.Contains(result.Reply, "联调等待设备批准") {
		t.Fatalf("GLM did not produce the observed local state: error=%q, diagnostics=%d, reply=%q", result.Error, calls.Load(), result.Reply)
	}
}
