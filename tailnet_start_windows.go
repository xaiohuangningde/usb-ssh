package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/windows"
)

const enrollmentKeyFile = "tailscale-auth.key"

func startTailnet(ctx context.Context, dir string) error {
	return startTailnetWithWindow(ctx, dir, nil)
}

func startTailnetWithWindow(ctx context.Context, dir string, window *fieldState) error {
	allowed, err := loadControllerKey(dir)
	if err != nil {
		return err
	}
	authKey, err := loadEnrollmentKey(dir)
	if err != nil {
		return err
	}
	stateDir, err := tailnetStateDir(allowed)
	if err != nil {
		return err
	}
	lock, err := lockProfile(stateDir)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(lock)
	host, err := loadHostKey(stateDir)
	if err != nil {
		return err
	}
	name := tailnetHostname(host.PublicKey())
	fingerprint := ssh.FingerprintSHA256(host.PublicKey())
	clearEnrollmentEnvironment()
	previousLog := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(previousLog)

	var output sync.Mutex
	var piTasks *sshPiTasks
	if window == nil {
		fmt.Println("[SSH] 连接中   Enter 退出")
	} else {
		if window.retry != nil {
			piTasks = &sshPiTasks{submit: window.queuePiTaskWithID, receipt: window.piTasks.receipt}
		}
		fmt.Printf("[SSH] 连接中   设备码 %s\n", name[len(name)-8:])
	}
	err = runTailnet(ctx, tailnetOptions{StateDir: stateDir, Hostname: name, AuthKey: authKey}, func(update tailnetUpdate) {
		output.Lock()
		defer output.Unlock()
		if window != nil {
			window.connection(update, name, fingerprint)
		}
		if validHost(update.Address) && update.State == "Running" {
			fmt.Println("\n[SSH] 已就绪。请保持窗口打开。")
			printTailnetConnection(name, update.Address, fingerprint)
			return
		}
		if update.EnrollmentURL != "" && trustedEnrollmentURL(update.EnrollmentURL) {
			fmt.Println("\n[SSH] 等待授权。请私下发给管理者。")
			fmt.Printf("授权地址  %s\n", update.EnrollmentURL)
			printTailnetConnection(name, name, fingerprint)
			return
		}
		switch update.State {
		case "NeedsMachineAuth":
			fmt.Println("[SSH] 等待 Tailscale 管理员批准设备。")
		case "NeedsLogin":
			fmt.Println("[SSH] 正在获取授权地址。")
		case "Starting", "Running":
		case "Stopped", "NoState":
			fmt.Println("[SSH] 等待 Tailscale 连接。")
		default:
			fmt.Println("[SSH] 等待就绪。")
		}
	}, func(sessionCtx context.Context, conn net.Conn) {
		serveSSH(sessionCtx, conn, host, allowed, func(connected bool) {
			output.Lock()
			defer output.Unlock()
			if window != nil {
				window.session(connected)
			}
			printSession(connected)
		}, piTasks)
	})
	if err != nil && ctx.Err() == nil {
		return err
	}
	fmt.Println("远程访问已停止。")
	return nil
}

func tailnetStateDir(controller ssh.PublicKey) (string, error) {
	appData, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	controllerID := sha256.Sum256(controller.Marshal())
	stateDir := filepath.Join(appData, "USB SSH", fmt.Sprintf("%x", controllerID[:12]))
	return stateDir, os.MkdirAll(stateDir, 0700)
}

func localTailnetDevice(dir string) (string, error) {
	controller, err := loadControllerKey(dir)
	if err != nil {
		return "", err
	}
	stateDir, err := tailnetStateDir(controller)
	if err != nil {
		return "", err
	}
	lock, err := lockProfile(stateDir)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(lock)
	host, err := loadHostKey(stateDir)
	if err != nil {
		return "", err
	}
	return tailnetHostname(host.PublicKey()), nil
}

func lockProfile(dir string) (windows.Handle, error) {
	path, err := windows.UTF16PtrFromString(filepath.Join(dir, "running.lock"))
	if err != nil {
		return 0, err
	}
	file, err := windows.CreateFile(path, windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return 0, errors.New("此 Windows 账号已有 USB SSH 正在运行。请先关闭原窗口，再启动此模式")
	}
	return file, err
}

func loadHostKey(dir string) (ssh.Signer, error) {
	path := filepath.Join(dir, "host.key")
	data, err := readSmall(path)
	if err == nil {
		return ssh.ParsePrivateKey(data)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(privateKey, "usb-ssh-host")
	if err != nil {
		return nil, err
	}
	temporary, err := os.CreateTemp(dir, "host-*.tmp")
	if err != nil {
		return nil, err
	}
	defer os.Remove(temporary.Name())
	writeErr := pem.Encode(temporary, block)
	if err := errors.Join(writeErr, temporary.Close()); err != nil {
		return nil, err
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return nil, err
	}
	return ssh.NewSignerFromKey(privateKey)
}

func loadEnrollmentKey(dir string) (string, error) {
	data, err := readSmall(filepath.Join(dir, enrollmentKeyFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(data))
	if !strings.HasPrefix(key, "tskey-auth-") || strings.ContainsAny(key, " \t\r\n") {
		return "", fmt.Errorf("%s 需要填写一行 Tailscale 设备接入密钥", enrollmentKeyFile)
	}
	return key, nil
}

func clearEnrollmentEnvironment() {
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		name := strings.ToUpper(key)
		if strings.HasPrefix(name, "TS_") || strings.HasPrefix(name, "TSNET_") {
			os.Unsetenv(key)
		}
	}
}

func trustedEnrollmentURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host == "login.tailscale.com" && parsed.User == nil
}

func tailnetHostname(key ssh.PublicKey) string {
	digest := sha256.Sum256(key.Marshal())
	return fmt.Sprintf("usb-ssh-%x", digest[:8])
}

func printTailnetConnection(name, address, fingerprint string) {
	fmt.Println(tailnetCommand(name, address))
	fmt.Printf("Windows 主机指纹  %s\n", fingerprint)
}

func tailnetCommand(name, address string) string {
	return fmt.Sprintf("ssh -T -i ~/.ssh/id_usb_ssh -o IdentitiesOnly=yes -p %d -o HostKeyAlias=%s -o StrictHostKeyChecking=ask %s@%s", tailnetSSHPort, name, loginUser, address)
}
