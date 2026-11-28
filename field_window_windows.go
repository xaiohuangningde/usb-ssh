package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type fieldStatus struct {
	Phase       string `json:"phase"`
	Detail      string `json:"detail"`
	EnrollURL   string `json:"enroll_url"`
	SSHCommand  string `json:"ssh_command"`
	Fingerprint string `json:"fingerprint"`
	AgentStatus string `json:"agent_status"`
}

type fieldState struct {
	mu        sync.Mutex
	status    fieldStatus
	active    bool
	lastRetry time.Time
	retry     chan struct{}
	logAction func(string)
	board     *fieldBoard
	piTasks   fieldPiTasks
}

func (field *fieldState) snapshot() fieldStatus {
	field.mu.Lock()
	defer field.mu.Unlock()
	status := field.status
	if field.active && status.Phase == "已就绪" {
		status.Phase = "SSH 会话中"
	}
	return status
}

func (field *fieldState) connection(update tailnetUpdate, name, fingerprint string) {
	field.mu.Lock()
	defer field.mu.Unlock()
	field.status.Phase = "连接中"
	field.status.Detail = "正在接入 Tailscale 私网。"
	field.status.Fingerprint = fingerprint
	field.status.EnrollURL = ""
	field.status.SSHCommand = ""
	if update.State == "Running" && validHost(update.Address) {
		field.status.Phase = "已就绪"
		field.status.Detail = "SSH 已在私网中就绪。请保持窗口打开。"
		field.status.SSHCommand = tailnetCommand(name, update.Address)
		return
	}
	if trustedEnrollmentURL(update.EnrollmentURL) {
		field.status.Phase = "等待授权"
		field.status.Detail = "首次接入。将此窗口拍给管理者，批准后即可连接。"
		field.status.EnrollURL = update.EnrollmentURL
		field.status.SSHCommand = tailnetCommand(name, name)
		return
	}
	if update.State == "NeedsMachineAuth" {
		field.status.Phase = "等待审批"
		field.status.Detail = "请由 Tailscale 网络管理员批准此设备。"
	}
}

func (field *fieldState) session(active bool) {
	field.mu.Lock()
	defer field.mu.Unlock()
	field.active = active
}

func (field *fieldState) agent(label string) {
	field.mu.Lock()
	defer field.mu.Unlock()
	field.status.AgentStatus = label
}

func (field *fieldState) fault(err error) {
	field.mu.Lock()
	defer field.mu.Unlock()
	field.status.Phase = "SSH 启动失败"
	field.status.Detail = err.Error()
	field.status.EnrollURL = ""
	field.status.SSHCommand = ""
}

func runFieldWindow(parent context.Context, dir string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	origin := "http://" + listener.Addr().String()
	token := rand.Text()
	field := &fieldState{status: fieldStatus{Phase: "连接中", Detail: "正在启动 USB SSH。"}}
	pi, err := newPiRunner(dir, origin, token)
	if err != nil {
		field.agent("Pi 配置未就绪")
	} else {
		defer pi.close()
		field.agent("GLM 已配置")
	}
	server := &http.Server{
		Handler: fieldHandler(field, pi, token), ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go server.Serve(listener)
	defer server.Close()
	window := exec.CommandContext(ctx, filepath.Join(dir, "runtime", "FieldWindow.exe"), origin, token)
	if err := window.Start(); err != nil {
		return fmt.Errorf("无法打开 USB SSH 助手窗口: %w", err)
	}
	windowDone := make(chan struct{})
	go func() {
		window.Wait()
		cancel()
		close(windowDone)
	}()
	defer func() {
		cancel()
		<-windowDone
	}()
	if err := startTailnetWithWindow(ctx, dir, field); err != nil && ctx.Err() == nil {
		field.fault(err)
	}
	<-ctx.Done()
	return nil
}

type fieldChat struct {
	Message string `json:"message"`
}

type fieldReply struct {
	Reply string `json:"reply"`
	Error string `json:"error"`
}

func fieldHandler(field *fieldState, pi *piRunner, token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		writeFieldJSON(w, field.snapshot())
	})
	mux.HandleFunc("GET /diagnostics", func(w http.ResponseWriter, r *http.Request) {
		field.record("读取 SSH 连接状态")
		status := field.snapshot()
		writeFieldJSON(w, map[string]any{"ssh_state": status.Phase, "authorization_pending": status.EnrollURL != "", "ssh_ready": status.Phase == "已就绪" || status.Phase == "SSH 会话中"})
	})
	if field.retry != nil {
		mux.HandleFunc("GET /pi/task", func(w http.ResponseWriter, _ *http.Request) {
			writeFieldJSON(w, field.piTasks.poll())
		})
		mux.HandleFunc("POST /pi/task", func(w http.ResponseWriter, r *http.Request) {
			var receipt struct {
				ID uint64 `json:"id"`
			}
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 128)).Decode(&receipt) != nil || receipt.ID == 0 {
				http.Error(w, "invalid Pi task receipt", http.StatusBadRequest)
				return
			}
			field.piTasks.acknowledge(receipt.ID)
			w.WriteHeader(http.StatusNoContent)
		})
		mux.HandleFunc("GET /network-check", func(w http.ResponseWriter, r *http.Request) {
			field.record("检测 Tailscale 和 GLM 的出站连接")
			writeFieldJSON(w, checkFieldNetwork(r.Context()))
		})
		mux.HandleFunc("POST /reconnect", func(w http.ResponseWriter, r *http.Request) {
			result := field.requestRetry()
			field.record(result)
			writeFieldJSON(w, map[string]string{"result": result})
		})
	}
	if field.board != nil {
		mux.HandleFunc("GET /board/notes", func(w http.ResponseWriter, r *http.Request) {
			writeFieldJSON(w, field.board.inbox())
		})
		mux.HandleFunc("POST /board/notes", func(w http.ResponseWriter, r *http.Request) {
			var note fieldChat
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&note) != nil || field.board.sendNote(r.Context(), note.Message) != nil {
				writeFieldJSON(w, fieldReply{Error: "留言未发出，请检查内容和公网连接。"})
				return
			}
			writeFieldJSON(w, fieldReply{Reply: "留言已发出。"})
		})
	}
	active := make(chan struct{}, 1)
	mux.HandleFunc("POST /chat", func(w http.ResponseWriter, r *http.Request) {
		var chat fieldChat
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&chat) != nil || strings.TrimSpace(chat.Message) == "" || len(chat.Message) > 6000 {
			writeFieldJSON(w, fieldReply{Error: "请输入简短的连接或维护问题。"})
			return
		}
		if pi == nil {
			writeFieldJSON(w, fieldReply{Error: "请确认运行目录包含完整的 Pi 和 GLM 配置。"})
			return
		}
		select {
		case active <- struct{}{}:
			defer func() { <-active }()
		default:
			writeFieldJSON(w, fieldReply{Error: "Pi 正在回答上一条消息。"})
			return
		}
		field.agent("GLM 正在回答")
		response, err := pi.chat(r.Context(), strings.TrimSpace(chat.Message))
		if err != nil {
			field.agent("GLM 调用失败")
			writeFieldJSON(w, fieldReply{Error: err.Error()})
			return
		}
		field.agent("GLM 已回应")
		writeFieldJSON(w, fieldReply{Reply: response})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeFieldJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(data)
}

func showStartupError(err error) {
	message, _ := windows.UTF16PtrFromString(err.Error())
	title, _ := windows.UTF16PtrFromString("USB SSH 助手")
	dialog := windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW")
	dialog.Call(0, uintptr(unsafe.Pointer(message)), uintptr(unsafe.Pointer(title)), 0x10)
}
