package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/windows"
)

func TestPortableExe(t *testing.T) {
	exe := os.Getenv("USB_SSH_TEST_EXE")
	if exe == "" {
		t.Skip("set USB_SSH_TEST_EXE to exercise the packaged executable")
	}
	openSSH, err := exec.LookPath("ssh.exe")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	app := writeTestFile(t, dir, "USB-SSH.exe", binary)
	runTestCommand(t, app, "--prepare")
	first, err := readTunnelKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	runTestCommand(t, app, "--prepare")
	tunnel, err := readTunnelKey(dir)
	if err != nil || ssh.FingerprintSHA256(first.PublicKey()) != ssh.FingerprintSHA256(tunnel.PublicKey()) {
		t.Fatal("--prepare changed the USB tunnel key", err)
	}
	controller := testSigner(t, dir, "controller.key")
	testSigner(t, dir, "wrong.key")
	relayHost := testSigner(t, dir, "relay-host.key")
	writeTestFile(t, dir, controllerKey, ssh.MarshalAuthorizedKey(controller.PublicKey()))
	unused := testListener(t)
	forwardPort := unused.Addr().(*net.TCPAddr).Port
	unused.Close()
	forwardAddress := net.JoinHostPort("127.0.0.1", strconv.Itoa(forwardPort))
	operatorName, tunnelName := "test_operator", "test_tunnel"
	relay := testListener(t)
	reconnect := make(chan net.Conn, 2)
	go testRelay(relay, relayHost, tunnelName, tunnel.PublicKey(), operatorName, controller.PublicKey(), forwardAddress, reconnect)
	cfg := relayConfig{
		Address: relay.Addr().String(), TunnelUser: tunnelName, OperatorUser: operatorName,
		Fingerprint: ssh.FingerprintSHA256(relayHost.PublicKey()), ForwardPort: forwardPort,
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dir, configFile, data)
	runTestCommand(t, app, "--check")

	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	defer cancel()
	process := exec.CommandContext(ctx, app)
	stdin, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	process.Stderr = os.Stderr
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		process.Wait()
	}()
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	readLine := func(prefix string) string {
		t.Helper()
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatal("EXE exited while waiting for", prefix)
				}
				t.Log(line)
				if strings.HasPrefix(line, prefix) {
					return line
				}
			case <-ctx.Done():
				t.Fatal("timed out while waiting for", prefix)
			}
		}
	}
	line := readLine("ssh -T -J ")
	fingerprint := strings.TrimPrefix(readLine("Windows 主机指纹  "), "Windows 主机指纹  ")
	oldTunnel := <-reconnect
	op, err := ssh.Dial("tcp", cfg.Address, &ssh.ClientConfig{
		User: operatorName, Auth: []ssh.AuthMethod{ssh.PublicKeys(controller)},
		HostKeyCallback: ssh.FixedHostKey(relayHost.PublicKey()), Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	pipe, err := op.Dial("tcp", forwardAddress)
	if err != nil {
		t.Fatal(err)
	}
	var windowsKey ssh.PublicKey
	conn, chans, reqs, err := ssh.NewClientConn(pipe, forwardAddress, &ssh.ClientConfig{
		User: loginUser, Auth: []ssh.AuthMethod{ssh.PublicKeys(controller)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != fingerprint {
				return errors.New("fingerprint does not match the screen")
			}
			windowsKey = key
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ssh.NewClient(conn, chans, reqs).Close()
	readLine("远程管理者已断开")
	if line != commandLine(cfg, windowsKey) {
		t.Fatal("displayed connection command is incorrect", line)
	}
	alias := strings.Fields(line)[9]
	alias = strings.TrimPrefix(alias, "HostKeyAlias=")
	host, port, _ := net.SplitHostPort(cfg.Address)
	hosts := fmt.Sprintf("[%s]:%s %s%s %s", host, port, ssh.MarshalAuthorizedKey(relayHost.PublicKey()), alias, ssh.MarshalAuthorizedKey(windowsKey))
	knownHosts := writeTestFile(t, dir, "known_hosts", []byte(hosts))
	sshConfig := func(name, key string) string {
		contents := fmt.Sprintf("Host *\n  BatchMode yes\n  IdentitiesOnly yes\n  ConnectTimeout 8\n  StrictHostKeyChecking yes\n  UserKnownHostsFile %q\nMatch user %s\n  IdentityFile %q\nMatch user %s\n  IdentityFile %q\n",
			filepath.ToSlash(knownHosts), operatorName, filepath.ToSlash(filepath.Join(dir, "controller.key")), loginUser, filepath.ToSlash(filepath.Join(dir, key)))
		return writeTestFile(t, dir, name, []byte(contents))
	}
	goodConfig := sshConfig("good.conf", "controller.key")
	badConfig := sshConfig("bad.conf", "wrong.key")
	invoke := func(config, input string, command ...string) (string, error) {
		args := append([]string{"-F", config}, strings.Fields(line)[1:]...)
		cmd := exec.CommandContext(ctx, openSSH, append(args, command...)...)
		cmd.Stdin = strings.NewReader(input)
		result, err := cmd.CombinedOutput()
		return string(result), err
	}
	if result, err := invoke(goodConfig, "", "Write-Output USB_SSH_OK; exit 7"); !strings.Contains(result, "USB_SSH_OK") || err == nil || err.Error() != "exit status 7" {
		t.Fatalf("command output/exit status: %q, %v", result, err)
	}
	readLine("远程管理者已断开")
	if result, err := invoke(goodConfig, "Write-Output USB_SHELL_OK\r\nexit\r\n"); err != nil || !strings.Contains(result, "USB_SHELL_OK") {
		t.Fatalf("shell: %q, %v", result, err)
	}
	readLine("远程管理者已断开")
	if result, err := invoke(badConfig, "", "hostname"); err == nil || !strings.Contains(result, "Permission denied (publickey)") {
		t.Fatalf("wrong key: %q, %v", result, err)
	}
	oldTunnel.Close()
	readLine("中转就绪")
	if restarted := readLine("ssh -T -J "); restarted != line {
		t.Fatal("reconnecting changed the Windows host identity")
	}
	if result, err := invoke(goodConfig, "", "Write-Output USB_RECONNECT_OK"); err != nil || !strings.Contains(result, "USB_RECONNECT_OK") {
		t.Fatalf("reconnect: %q, %v", result, err)
	}
	readLine("远程管理者已断开")
	args := append([]string{"-F", goodConfig}, strings.Fields(line)[1:]...)
	remoteShell := exec.CommandContext(ctx, openSSH, append(args, "Write-Output $PID; Start-Sleep -Seconds 300")...)
	remoteOutput, err := remoteShell.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	remoteShell.Stderr = os.Stderr
	if err := remoteShell.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		remoteShell.Process.Kill()
		remoteShell.Wait()
	}()
	pidLine, err := bufio.NewReader(remoteOutput).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.ParseUint(strings.TrimSpace(pidLine), 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	shellHandle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(shellHandle)
	if _, err := fmt.Fprintln(stdin); err != nil {
		t.Fatal(err)
	}
	readLine("远程访问已停止")
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	if remoteShell.Wait() == nil {
		t.Fatal("the SSH command continued after Enter stopped the EXE")
	}
	if status, err := windows.WaitForSingleObject(shellHandle, 5000); err != nil || status != windows.WAIT_OBJECT_0 {
		t.Fatalf("PowerShell remained after the EXE disconnected: %d, %v", status, err)
	}
}

func testListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return listener
}

func runTestCommand(t *testing.T, program string, args ...string) {
	t.Helper()
	if result, err := exec.Command(program, args...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, result)
	}
}

func writeTestFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func testSigner(t *testing.T, dir, name string) ssh.Signer {
	t.Helper()
	_, secret, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(secret, name)
	if err != nil {
		t.Fatal(err)
	}
	path := writeTestFile(t, dir, name, pem.EncodeToMemory(block))
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	runTestCommand(t, "icacls.exe", path, "/inheritance:r", "/grant:r", "*"+account.Uid+":F")
	signer, err := ssh.NewSignerFromKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

type forwardRequest struct {
	Host string
	Port uint32
}

type forwardChannel struct {
	Host       string
	Port       uint32
	Origin     string
	OriginPort uint32
}

func testRelay(listener net.Listener, host ssh.Signer, tunnelUser string, tunnelKey ssh.PublicKey, operatorUser string, operatorKey ssh.PublicKey, forwardAddress string, opened chan<- net.Conn) {
	config := &ssh.ServerConfig{PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		fingerprint := ssh.FingerprintSHA256(key)
		if conn.User() == tunnelUser && fingerprint == ssh.FingerprintSHA256(tunnelKey) || conn.User() == operatorUser && fingerprint == ssh.FingerprintSHA256(operatorKey) {
			return nil, nil
		}
		return nil, errors.New("unknown key")
	}}
	config.AddHostKey(host)
	for {
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer raw.Close()
			conn, channels, requests, err := ssh.NewServerConn(raw, config)
			if err != nil {
				return
			}
			defer conn.Close()
			if conn.User() == tunnelUser {
				go func() {
					for channel := range channels {
						channel.Reject(ssh.Prohibited, "test relay")
					}
				}()
				serveTestForward(conn, raw, requests, forwardAddress, opened)
				return
			}
			go ssh.DiscardRequests(requests)
			for channel := range channels {
				go serveTestJump(channel, forwardAddress)
			}
		}()
	}
}

func serveTestForward(conn *ssh.ServerConn, raw net.Conn, requests <-chan *ssh.Request, target string, opened chan<- net.Conn) {
	var listener net.Listener
	defer func() {
		if listener != nil {
			listener.Close()
		}
	}()
	for request := range requests {
		var addr forwardRequest
		if request.Type != "tcpip-forward" || listener != nil || ssh.Unmarshal(request.Payload, &addr) != nil || net.JoinHostPort(addr.Host, fmt.Sprint(addr.Port)) != target {
			request.Reply(false, nil)
			continue
		}
		var err error
		listener, err = net.Listen("tcp4", target)
		request.Reply(err == nil, nil)
		if err == nil {
			go acceptTestForward(conn, listener, addr)
			opened <- raw
		}
	}
}

func acceptTestForward(conn *ssh.ServerConn, listener net.Listener, addr forwardRequest) {
	for {
		peer, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer peer.Close()
			payload := forwardChannel{addr.Host, addr.Port, "127.0.0.1", uint32(peer.RemoteAddr().(*net.TCPAddr).Port)}
			channel, requests, err := conn.OpenChannel("forwarded-tcpip", ssh.Marshal(payload))
			if err != nil {
				return
			}
			go ssh.DiscardRequests(requests)
			bridgeTestConn(channel, peer.(*net.TCPConn))
		}()
	}
}

func serveTestJump(open ssh.NewChannel, target string) {
	var payload forwardChannel
	if open.ChannelType() != "direct-tcpip" || ssh.Unmarshal(open.ExtraData(), &payload) != nil || net.JoinHostPort(payload.Host, fmt.Sprint(payload.Port)) != target {
		open.Reject(ssh.Prohibited, "test relay")
		return
	}
	peer, err := net.DialTimeout("tcp4", target, 2*time.Second)
	if err != nil {
		open.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer peer.Close()
	channel, requests, err := open.Accept()
	if err != nil {
		return
	}
	go ssh.DiscardRequests(requests)
	bridgeTestConn(channel, peer.(*net.TCPConn))
}

func bridgeTestConn(channel ssh.Channel, tcp *net.TCPConn) {
	defer channel.Close()
	defer tcp.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		io.Copy(tcp, channel)
		tcp.CloseWrite()
	}()
	io.Copy(channel, tcp)
	channel.CloseWrite()
	<-done
}
