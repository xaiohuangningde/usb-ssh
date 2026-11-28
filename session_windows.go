package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/windows"
	"usb-ssh/internal/sshwire"
)

type sshPiTasks struct {
	submit  func(string, string) error
	receipt func(string) string
}

func serveSSH(ctx context.Context, raw net.Conn, host ssh.Signer, allowed ssh.PublicKey, onSession func(bool), tasks *sshPiTasks) {
	defer raw.Close()
	closeOnCancel := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer closeOnCancel()

	allowedKey := allowed.Marshal()
	config := &ssh.ServerConfig{
		MaxAuthTries: 3,
		PublicKeyCallback: func(connection ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if connection.User() != loginUser || !bytes.Equal(key.Marshal(), allowedKey) {
				return nil, errors.New("SSH key not authorized")
			}
			return nil, nil
		},
	}
	if tasks != nil {
		config.ServerVersion = sshwire.PiTaskServerVersion
	}
	config.AddHostKey(host)
	timeout := time.AfterFunc(12*time.Second, func() { _ = raw.Close() })
	connection, channels, requests, err := ssh.NewServerConn(raw, config)
	inTime := timeout.Stop()
	if err != nil {
		return
	}
	defer connection.Close()
	if !inTime || ctx.Err() != nil {
		return
	}

	onSession(true)
	defer onSession(false)
	go ssh.DiscardRequests(requests)
	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var finished chan struct{}
	for incoming := range channels {
		if incoming.ChannelType() != "session" || finished != nil {
			_ = incoming.Reject(ssh.Prohibited, "only one shell or command session is available")
			continue
		}
		channel, sessionRequests, err := incoming.Accept()
		if err != nil {
			return
		}
		finished = make(chan struct{})
		go func() {
			defer close(finished)
			runSSHSession(sessionCtx, channel, sessionRequests, tasks)
			_ = connection.Close()
		}()
	}
	cancel()
	if finished != nil {
		<-finished
	}
}

const consoleUTF8 = "$ProgressPreference = 'SilentlyContinue'; [Console]::InputEncoding = [Console]::OutputEncoding = $OutputEncoding = [System.Text.UTF8Encoding]::new($false)"
const maxSSHCommandBytes = 8192

func runSSHSession(ctx context.Context, channel ssh.Channel, requests <-chan *ssh.Request, tasks *sshPiTasks) {
	defer channel.Close()
	for request := range requests {
		var payload struct{ Command string }
		shell := request.Type == "shell" && len(request.Payload) == 0
		validExec := request.Type == "exec" && len(request.Payload) <= maxSSHCommandBytes+4 &&
			ssh.Unmarshal(request.Payload, &payload) == nil && utf8.ValidString(payload.Command)
		if !shell && !validExec {
			_ = request.Reply(false, nil)
			continue
		}
		if err := request.Reply(true, nil); err != nil {
			return
		}
		if action, args := splitPiTask(payload.Command); action != "" {
			status := handleSSHPiTask(channel, tasks, action, args)
			_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
			return
		}
		commandCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			ssh.DiscardRequests(requests)
			cancel()
		}()
		status, err := runPowerShell(commandCtx, channel, shellArguments(payload.Command, shell), shell)
		if err != nil && commandCtx.Err() == nil {
			_, _ = fmt.Fprintf(channel.Stderr(), "USB SSH PowerShell: %v\r\n", err)
		}
		_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}

func splitPiTask(command string) (string, string) {
	command = strings.TrimLeftFunc(command, unicode.IsSpace)
	end := strings.IndexFunc(command, func(character rune) bool {
		return unicode.IsSpace(character) || unicode.IsControl(character)
	})
	keyword := command
	if end >= 0 {
		keyword = command[:end]
	}
	action := strings.ToLower(keyword)
	switch action {
	case "pi-task", "pi-task-id", "pi-task-status":
		if end >= 0 {
			separator, _ := utf8.DecodeRuneInString(command[end:])
			if unicode.IsSpace(separator) {
				return action, strings.TrimSpace(command[end:])
			}
		}
		return action, ""
	default:
		return "", ""
	}
}

func handleSSHPiTask(channel ssh.Channel, tasks *sshPiTasks, action, args string) uint32 {
	id, text := "", args
	if action == "pi-task-status" {
		if !sshwire.ValidTaskID(args) {
			_, _ = io.WriteString(channel.Stderr(), "请输入有效的 Pi 任务编号。\r\n")
			return 2
		}
		if tasks == nil {
			_, _ = io.WriteString(channel.Stderr(), "此 SSH 会话没有现场 Pi 终端。\r\n")
			return 1
		}
		_, _ = fmt.Fprintln(channel, tasks.receipt(strings.ToLower(args)))
		return 0
	}
	if action == "pi-task-id" {
		separator := strings.IndexFunc(args, unicode.IsSpace)
		if separator < 0 || !sshwire.ValidTaskID(args[:separator]) {
			_, _ = io.WriteString(channel.Stderr(), "请输入有效的 Pi 任务编号和任务文本。\r\n")
			return 2
		}
		id, text = strings.ToLower(args[:separator]), strings.TrimSpace(args[separator:])
	}
	if text == "" || strings.ContainsFunc(text, func(character rune) bool {
		return unicode.IsControl(character) && character != '\t' && character != '\r' && character != '\n'
	}) {
		_, _ = io.WriteString(channel.Stderr(), "用法：pi-task <任务文本>\r\n")
		return 2
	}
	if tasks == nil {
		_, _ = io.WriteString(channel.Stderr(), "此 SSH 会话没有现场 Pi 终端。\r\n")
		return 1
	}
	if err := tasks.submit(id, text); err != nil {
		_, _ = fmt.Fprintf(channel.Stderr(), "Pi 任务未入队：%v\r\n", err)
		return 1
	}
	if id == "" {
		_, _ = io.WriteString(channel, "Pi 任务已排队。\r\n")
	} else {
		_, _ = fmt.Fprintln(channel, tasks.receipt(id))
	}
	return 0
}

func shellArguments(command string, shell bool) []string {
	arguments := []string{"-NoLogo", "-NoProfile"}
	if shell {
		return append(arguments, "-Command", "-")
	}
	script := utf16.Encode([]rune(consoleUTF8 + "\n" + command))
	encoded := make([]byte, len(script)*2)
	for index, character := range script {
		binary.LittleEndian.PutUint16(encoded[index*2:], character)
	}
	return append(arguments, "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(encoded))
}

func runPowerShell(ctx context.Context, channel ssh.Channel, arguments []string, shell bool) (uint32, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return 1, err
	}
	job, err := newSessionJob()
	if err != nil {
		return 1, err
	}
	defer windows.CloseHandle(job)

	command := exec.CommandContext(ctx, filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"), arguments...)
	command.Dir, _ = os.UserHomeDir()
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW}
	command.Stdout = channel
	command.Stderr = channel.Stderr()
	command.WaitDelay = 2 * time.Second
	command.Cancel = func() error {
		_ = windows.TerminateJobObject(job, 1)
		return command.Process.Kill()
	}
	stdin, err := command.StdinPipe()
	if err != nil {
		return 1, err
	}
	defer stdin.Close()
	if err := command.Start(); err != nil {
		return 1, err
	}
	// Attach the suspended process before a remote command can create children.
	if err := attachPowerShell(job, uint32(command.Process.Pid)); err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		return 1, fmt.Errorf("start console in job: %w", err)
	}

	go func() {
		defer stdin.Close()
		if shell {
			if _, err := io.WriteString(stdin, consoleUTF8+"\r\n"); err != nil {
				return
			}
		}
		_, _ = io.Copy(stdin, channel)
	}()
	if shell {
		_, _ = io.WriteString(channel, "Windows PowerShell. Type a command and press Enter. Type exit to disconnect.\r\n")
	}
	err = command.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return uint32(exit.ExitCode()), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func newSessionJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create console job: %w", err)
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		windows.CloseHandle(job)
		return 0, fmt.Errorf("configure console job: %w", err)
	}
	return job, nil
}

func attachPowerShell(job windows.Handle, pid uint32) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		return err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err := windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID == pid {
			thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if err != nil {
				return err
			}
			defer windows.CloseHandle(thread)
			_, err = windows.ResumeThread(thread)
			return err
		}
	}
	return errors.New("suspended console thread not found")
}
