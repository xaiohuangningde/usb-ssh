package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/windows"
	"tailscale.com/net/tsaddr"
	"usb-ssh/internal/sshwire"
)

var deviceName = regexp.MustCompile(`^usb-ssh-[a-f0-9]{16}$`)
var deviceCode = regexp.MustCompile(`^[a-f0-9]{8}$`)

type tailnetStatus struct {
	BackendState string
	Peer         map[string]*struct {
		HostName     string
		OS           string
		TailscaleIPs []string
		Online       bool
		InNetworkMap bool
		Expired      bool
		ShareeNode   bool
	}
}

type target struct {
	name string
	ip   netip.Addr
}

func (peer target) code() string { return peer.name[len(peer.name)-8:] }

type command struct {
	mode, selector, prompt, taskID string
}

const piCommandTimeout = 8 * time.Second

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if len(os.Args) == 1 && hasConsoleInput() {
			fmt.Print("按 Enter 退出。")
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		}
		os.Exit(1)
	}
}

func hasConsoleInput() bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &mode) == nil
}

func run(args []string) error {
	command, err := parseCommand(args)
	if err != nil {
		return err
	}
	if command.mode == "help" {
		fmt.Println(usageError())
		return nil
	}
	status, err := readTailnetStatus()
	if err != nil {
		return err
	}
	peers := visibleTargets(status)
	if command.mode == "list" {
		if len(peers) == 0 {
			fmt.Println("没有已批准且在线的 USB SSH 设备。")
		}
		printTargets(os.Stdout, peers)
		return nil
	}
	input := bufio.NewReader(os.Stdin)
	var peer target
	if len(args) == 0 && len(peers) > 1 && hasConsoleInput() {
		peer, err = promptTarget(input, os.Stdout, peers)
		if err == nil && peer.name == "" {
			return nil
		}
	} else {
		peer, err = selectTarget(peers, command.selector)
	}
	if err != nil {
		return err
	}
	connection, err := connectTarget(peer)
	if err != nil {
		return err
	}
	defer connection.Close()
	if command.mode == "check" {
		fmt.Printf("已验证 %s 的 SSH 连接。\n", peer.name)
		return nil
	}
	if command.mode == "task" || command.mode == "task-status" {
		return runPiCommand(connection, peer, command)
	}
	session, err := connection.NewSession()
	if err != nil {
		return fmt.Errorf("无法打开 %s 的 SSH 会话（%w）", peer.name, err)
	}
	defer session.Close()
	session.Stdout = os.Stdout
	session.Stderr = os.Stderr
	fmt.Printf("已连接 %s\n", peer.name)
	session.Stdin = input
	if err := session.Shell(); err != nil {
		return err
	}
	return session.Wait()
}

func runPiCommand(connection *ssh.Client, peer target, command command) error {
	version := string(connection.ServerVersion())
	var request, hint string
	if command.mode == "task-status" {
		if version != sshwire.PiTaskServerVersion {
			return errors.New("此现场版本需要更新才能查询 Pi 回执。")
		}
		request = "pi-task-status " + command.taskID
	} else {
		switch version {
		case sshwire.PiTaskServerVersion:
			var raw [16]byte
			if _, err := rand.Read(raw[:]); err != nil {
				return err
			}
			id := hex.EncodeToString(raw[:])
			fmt.Printf("Pi 任务编号 %s\n", id)
			request = "pi-task-id " + id + " " + command.prompt
			hint = fmt.Sprintf("可用 task-status %s %s 查询回执。", peer.name, id)
		case sshwire.PiTaskServerVersionV1:
			request = "pi-task " + command.prompt
			hint = "请先查看现场 Pi 终端，再决定是否重发。"
		default:
			return errors.New("现场版本未声明支持 Pi 任务。请先更新现场端。")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), piCommandTimeout)
	defer cancel()
	return runBoundedPiCommand(ctx, connection, request, hint, os.Stdout, os.Stderr)
}

func runBoundedPiCommand(ctx context.Context, connection *ssh.Client, request, hint string, stdout, stderr io.Writer) error {
	stop := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stop()
	session, err := connection.NewSession()
	if err != nil {
		if ctx.Err() != nil {
			return errors.New("打开 SSH 会话超时，请重试。")
		}
		return fmt.Errorf("无法打开 Pi 的 SSH 会话（%w）", err)
	}
	defer session.Close()
	session.Stdout, session.Stderr = stdout, stderr
	if err := session.Run(request); err != nil {
		var rejected *ssh.ExitError
		switch {
		case errors.As(err, &rejected):
			return fmt.Errorf("现场 Pi 返回失败（%w）", err)
		case hint != "" && ctx.Err() != nil:
			return fmt.Errorf("等待任务回执超时，结果未知。%s", hint)
		case hint != "":
			return fmt.Errorf("任务回执未知。%s（%w）", hint, err)
		case ctx.Err() != nil:
			return errors.New("查询 Pi 回执超时，请重试查询。")
		default:
			return fmt.Errorf("查询 Pi 回执失败（%w）", err)
		}
	}
	return nil
}

func printTargets(output io.Writer, peers []target) {
	for _, peer := range peers {
		fmt.Fprintf(output, "%s  %s  %s\n", peer.code(), peer.name, peer.ip)
	}
}

func promptTarget(input *bufio.Reader, output io.Writer, peers []target) (target, error) {
	printTargets(output, peers)
	for {
		fmt.Fprint(output, "设备码或完整设备名（空行退出）> ")
		line, err := input.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return target{}, err
		}
		selector := strings.ToLower(strings.TrimSpace(line))
		if selector == "" {
			return target{}, nil
		}
		peer, selectErr := selectTarget(peers, selector)
		if selectErr == nil {
			return peer, nil
		}
		fmt.Fprintln(output, selectErr)
		if errors.Is(err, io.EOF) {
			return target{}, nil
		}
	}
}

func parseCommand(args []string) (command, error) {
	cmd := command{mode: "shell"}
	if len(args) == 0 {
		return cmd, nil
	}
	switch args[0] {
	case "--help", "-h":
		if len(args) != 1 {
			return command{}, usageError()
		}
		cmd.mode = "help"
	case "list":
		if len(args) != 1 {
			return command{}, usageError()
		}
		cmd.mode = "list"
	case "check":
		if len(args) > 2 || len(args) == 2 && args[1] == "" {
			return command{}, usageError()
		}
		cmd.mode = "check"
		if len(args) == 2 {
			cmd.selector = args[1]
		}
	case "task":
		if len(args) < 3 || args[1] == "" {
			return command{}, usageError()
		}
		cmd.mode, cmd.selector = "task", args[1]
		cmd.prompt = strings.TrimSpace(strings.Join(args[2:], " "))
		if cmd.prompt == "" || len(cmd.prompt) > 2048 || !utf8.ValidString(cmd.prompt) || strings.ContainsFunc(cmd.prompt, func(character rune) bool {
			return unicode.IsControl(character) && character != '\n' && character != '\r' && character != '\t'
		}) {
			return command{}, errors.New("请输入有效的 Pi 任务，最多 2048 字节。")
		}
	case "task-status":
		if len(args) != 3 || args[1] == "" || !sshwire.ValidTaskID(args[2]) {
			return command{}, usageError()
		}
		cmd.mode, cmd.selector, cmd.taskID = "task-status", args[1], strings.ToLower(args[2])
	default:
		if len(args) != 1 || args[0] == "" {
			return command{}, usageError()
		}
		cmd.selector = args[0]
	}
	if cmd.selector != "" && !deviceCode.MatchString(cmd.selector) && !deviceName.MatchString(cmd.selector) {
		return command{}, errors.New("请输入 list 显示的设备短码或完整设备名。")
	}
	return cmd, nil
}

func usageError() error {
	return errors.New("用法\n  USB-SSH-Connect.exe [设备码]\n  USB-SSH-Connect.exe list\n  USB-SSH-Connect.exe check [设备码]\n  USB-SSH-Connect.exe task <设备码> <任务文本>\n  USB-SSH-Connect.exe task-status <设备码> <任务编号>")
}

func readTailnetStatus() (tailnetStatus, error) {
	var status tailnetStatus
	executable, err := exec.LookPath("tailscale.exe")
	if err != nil || !filepath.IsAbs(executable) {
		installed := filepath.Join(os.Getenv("ProgramFiles"), "Tailscale", "tailscale.exe")
		if !filepath.IsAbs(installed) {
			return status, errors.New("找不到本机 Tailscale 客户端。")
		}
		info, statErr := os.Stat(installed)
		if statErr != nil || !info.Mode().IsRegular() {
			return status, errors.New("找不到本机 Tailscale 客户端。")
		}
		executable = installed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	query := exec.CommandContext(ctx, executable, "status", "--json")
	query.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	data, err := query.Output()
	if err != nil {
		return status, errors.New("无法读取本机 Tailscale 状态。请确认已登录。")
	}
	if err := json.Unmarshal(data, &status); err != nil {
		return status, errors.New("本机 Tailscale 返回了无效状态。")
	}
	if status.BackendState != "Running" {
		return status, errors.New("本机 Tailscale 尚未连接。")
	}
	return status, nil
}

func visibleTargets(status tailnetStatus) []target {
	var peers []target
	for _, entry := range status.Peer {
		if entry == nil || !entry.Online || !entry.InNetworkMap || entry.Expired || entry.ShareeNode ||
			!strings.EqualFold(entry.OS, "windows") || !deviceName.MatchString(entry.HostName) {
			continue
		}
		for _, text := range entry.TailscaleIPs {
			if address, err := netip.ParseAddr(text); err == nil && tsaddr.IsTailscaleIPv4(address) {
				peers = append(peers, target{entry.HostName, address})
				break
			}
		}
	}
	sort.Slice(peers, func(i, j int) bool {
		if peers[i].name == peers[j].name {
			return peers[i].ip.Less(peers[j].ip)
		}
		return peers[i].name < peers[j].name
	})
	return peers
}

func selectTarget(peers []target, selector string) (target, error) {
	var selected target
	for _, peer := range peers {
		if selector != "" && selector != peer.name && selector != peer.code() {
			continue
		}
		if selected.name != "" {
			return target{}, errors.New("匹配到多台设备。请用 list 查看并指定完整设备名。")
		}
		selected = peer
	}
	if selected.name == "" {
		return target{}, errors.New("未找到匹配的在线设备。请确认现场已批准并保持 SSH 窗口打开。")
	}
	return selected, nil
}
