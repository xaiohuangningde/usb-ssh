package main

import (
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/derp/derpserver"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

func TestTailnetSSH(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	dir := t.TempDir()
	host, err := loadHostKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	previousKey, err := loadHostKey(dir)
	if err != nil || tailnetHostname(host.PublicKey()) != tailnetHostname(previousKey.PublicKey()) {
		t.Fatal("host identity changed on reopen", err)
	}
	manager := testSigner(t, dir, "manager.key")
	wrong := testSigner(t, dir, "wrong.key")
	const authKey = "integration-only"
	control := &testcontrol.Server{
		DERPMap:   testTailnetRelay(t),
		DNSConfig: &tailcfg.DNSConfig{Proxied: true}, MagicDNSDomain: "usb-test.ts.net",
		RequireAuthKey: authKey, Logf: logger.Discard,
	}
	control.HTTPTestServer = httptest.NewServer(control)
	t.Cleanup(control.HTTPTestServer.Close)
	ready := make(chan string, 1)
	finished := make(chan error, 1)
	defer func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("Tailscale server did not stop")
		}
	}()
	go func() {
		finished <- runTailnet(ctx, tailnetOptions{StateDir: dir, Hostname: tailnetHostname(host.PublicKey()), AuthKey: authKey, ControlURL: control.HTTPTestServer.URL}, func(update tailnetUpdate) {
			if update.State == "Running" && update.Address != "" {
				select {
				case ready <- update.Address:
				default:
				}
			}
		}, func(ctx context.Context, conn net.Conn) {
			serveSSH(ctx, conn, host, manager.PublicKey(), func(bool) {}, nil)
		})
	}()
	var address string
	select {
	case address = <-ready:
	case <-ctx.Done():
		t.Fatal("Tailscale server did not become ready")
	}
	viewer := &tsnet.Server{Dir: t.TempDir(), Hostname: "usb-controller", AuthKey: authKey, ControlURL: control.HTTPTestServer.URL, UserLogf: logger.Discard}
	defer viewer.Close()
	if _, err := viewer.Up(ctx); err != nil {
		t.Fatal(err)
	}
	endpoint := net.JoinHostPort(address, strconv.Itoa(tailnetSSHPort))
	dial := func(key ssh.Signer) (*ssh.Client, error) {
		conn, err := viewer.Dial(ctx, "tcp", endpoint)
		if err != nil {
			return nil, err
		}
		defer context.AfterFunc(ctx, func() { conn.Close() })()
		sshConn, chans, requests, err := ssh.NewClientConn(conn, endpoint, &ssh.ClientConfig{
			User: loginUser, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()), Auth: []ssh.AuthMethod{ssh.PublicKeys(key)},
		})
		if err != nil {
			conn.Close()
			return nil, err
		}
		return ssh.NewClient(sshConn, chans, requests), nil
	}
	if badClient, err := dial(wrong); err == nil {
		badClient.Close()
		t.Fatal("accepted an unauthorized key")
	} else if !strings.Contains(err.Error(), "unable to authenticate") {
		t.Fatal("wrong-key attempt did not reach SSH authentication", err)
	}
	client, err := dial(manager)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	command := "Write-Output $env:COMPUTERNAME; exit 7"
	result, err := session.CombinedOutput(command)
	var exit *ssh.ExitError
	if !strings.EqualFold(strings.TrimSpace(string(result)), os.Getenv("COMPUTERNAME")) || !errors.As(err, &exit) || exit.ExitStatus() != 7 {
		t.Fatalf("unexpected PowerShell result %q (%v) from %s", result, err, endpoint)
	}
}

func testTailnetRelay(t *testing.T) *tailcfg.DERPMap {
	t.Helper()
	relay := derpserver.New(key.NewNode(), logger.Discard)
	httpRelay := httptest.NewTLSServer(derpserver.Handler(relay))
	t.Cleanup(func() {
		relay.Close()
		httpRelay.Close()
	})
	port := httpRelay.Listener.Addr().(*net.TCPAddr).Port
	return &tailcfg.DERPMap{Regions: map[int]*tailcfg.DERPRegion{
		1: {
			RegionID: 1, RegionCode: "test",
			Nodes: []*tailcfg.DERPNode{{
				Name: "test", RegionID: 1, HostName: "127.0.0.1", IPv4: "127.0.0.1", IPv6: "none",
				STUNPort: -1, DERPPort: port, InsecureForTests: true,
			}},
		},
	}}
}
