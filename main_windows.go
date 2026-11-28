package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/windows"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "无法读取程序路径", err)
		os.Exit(1)
	}
	dir := filepath.Dir(exe)
	simpleLayout := filepath.Base(exe) == "启动SSH.exe"
	if simpleLayout {
		dir = filepath.Join(dir, "程序")
	}
	if len(os.Args) == 2 && os.Args[1] == adminSessionFlag {
		if !windows.GetCurrentProcessToken().IsElevated() {
			fmt.Fprintln(os.Stderr, "管理员 SSH 尚未获得 Windows 授权。请使用 USB-SSH-Admin.exe。")
			os.Exit(1)
		}
		if err := runAdministrativeSSH(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 {
		if err := configure(dir, os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if simpleLayout {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			fmt.Fprintln(os.Stderr, "找不到与启动SSH.exe同目录的「程序」文件夹。请完整解压 U 盘包。按 Enter 关闭。")
			bufio.NewReader(os.Stdin).ReadString('\n')
			os.Exit(1)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fieldWindow := !simpleLayout && filePresent(filepath.Join(dir, "runtime", "FieldWindow.exe"))
	fieldTerminal := simpleLayout || strings.EqualFold(filepath.Base(exe), "USB-SSH-Assistant.exe") || filePresent(filepath.Join(dir, "runtime", "node.exe"))
	if (fieldWindow || fieldTerminal) && windows.GetCurrentProcessToken().IsElevated() {
		fmt.Fprintln(os.Stderr, "请用 USB-SSH-Admin.exe 启动管理员 SSH，或用普通权限打开 Pi 助手。")
		bufio.NewReader(os.Stdin).ReadString('\n')
		os.Exit(1)
	}
	if fieldWindow {
		if err := runFieldWindow(ctx, dir); err != nil {
			showStartupError(err)
			os.Exit(1)
		}
		return
	}
	if fieldTerminal {
		if err := runFieldTerminal(ctx, dir); err != nil {
			fmt.Fprintf(os.Stderr, "启动失败：%v\n按 Enter 关闭。\n", err)
			bufio.NewReader(os.Stdin).ReadString('\n')
			os.Exit(1)
		}
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err == nil {
			cancel()
		}
	}()
	fmt.Println("USB SSH · Windows 远程会话")
	if err := start(ctx, dir); err != nil {
		fmt.Printf("\n无法启动：%v\n准备步骤见同目录的 使用说明.txt。按 Enter 关闭窗口。\n", err)
		select {
		case <-ctx.Done():
		case <-inputDone:
		}
		os.Exit(1)
	}
}

func filePresent(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func configure(dir string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("用法：USB-SSH.exe [--prepare | --check | --device]")
	}
	switch args[0] {
	case "--device":
		name, err := localTailnetDevice(dir)
		if err != nil {
			return err
		}
		fmt.Println(name)
		return nil
	case "--prepare":
		key, err := prepareKey(dir)
		if err != nil {
			return err
		}
		fmt.Printf("中转公钥已写入 %s.pub\n%s", tunnelKey, ssh.MarshalAuthorizedKey(key))
		return nil
	case "--check":
		if relay, err := usesRelay(dir); err != nil {
			return err
		} else if relay {
			if _, err := loadSettings(dir); err != nil {
				return err
			}
			fmt.Println("OpenSSH 中转配置有效。")
		} else {
			if _, err := loadControllerKey(dir); err != nil {
				return err
			}
			if _, err := loadEnrollmentKey(dir); err != nil {
				return err
			}
			fmt.Println("Tailscale 私网配置有效。")
		}
		return nil
	default:
		return fmt.Errorf("用法：USB-SSH.exe [--prepare | --check]")
	}
}

func usesRelay(dir string) (bool, error) {
	_, err := os.Stat(filepath.Join(dir, configFile))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func start(ctx context.Context, dir string) error {
	relay, err := usesRelay(dir)
	if err != nil {
		return err
	}
	if relay {
		return startRelay(ctx, dir)
	}
	return startTailnet(ctx, dir)
}

func startRelay(ctx context.Context, dir string) error {
	cfg, err := loadSettings(dir)
	if err != nil {
		return err
	}
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	host, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		return err
	}
	hostname, _ := os.Hostname()

	var output sync.Mutex
	var lastError string
	ready := func() {
		output.Lock()
		defer output.Unlock()
		lastError = ""
		fmt.Printf("\n中转就绪 · %s\n", hostname)
		fmt.Println("拍下连接命令和 Windows 主机指纹发给管理者。")
		fmt.Printf("\n%s\n", commandLine(cfg.relayConfig, host.PublicKey()))
		fmt.Printf("Windows 主机指纹  %s\n", ssh.FingerprintSHA256(host.PublicKey()))
		fmt.Println("请保持窗口打开。按 Enter 或关闭窗口结束远程访问。")
	}
	session := func(connected bool) {
		output.Lock()
		defer output.Unlock()
		printSession(connected)
	}
	fmt.Printf("正在连接中转机 %s。按 Enter 停止。\n", cfg.Address)
	for ctx.Err() == nil {
		err := runRelay(ctx, cfg, host, ready, session)
		if ctx.Err() != nil {
			break
		}
		if message := err.Error(); message != lastError {
			fmt.Printf("%s\n5 秒后自动重试。\n", message)
			lastError = message
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	fmt.Println("远程访问已停止。")
	return nil
}

func printSession(connected bool) {
	if connected {
		fmt.Println("远程管理者已通过公钥验证。")
	} else {
		fmt.Println("远程管理者已断开。")
	}
}

func commandLine(cfg relayConfig, host ssh.PublicKey) string {
	digest := sha256.Sum256(host.Marshal())
	return fmt.Sprintf("ssh -T -J %s@%s -p %d -o StrictHostKeyChecking=ask -o HostKeyAlias=usb-%x %s@127.0.0.1",
		cfg.OperatorUser, cfg.Address, cfg.ForwardPort, digest[:8], loginUser)
}
