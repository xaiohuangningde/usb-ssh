package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestVisibleTailnetTargetSelection(t *testing.T) {
	const fixtures = `{"Peer":{
		"first":{"HostName":"usb-ssh-12345678abcdef01","OS":"windows","Online":true,"InNetworkMap":true,"TailscaleIPs":["100.100.0.5"]},
		"second":{"HostName":"usb-ssh-87654321abcdef01","OS":"windows","Online":true,"InNetworkMap":true,"TailscaleIPs":["100.300.1.8","100.100.0.6"]},
		"offline":{"HostName":"usb-ssh-4444444421212121","OS":"windows","InNetworkMap":true,"TailscaleIPs":["100.100.0.1"]},
		"expired":{"HostName":"usb-ssh-6464646411111111","OS":"windows","Online":true,"InNetworkMap":true,"Expired":true,"TailscaleIPs":["100.100.0.2"]},
		"not_visible":{"HostName":"usb-ssh-3333333322222222","OS":"windows","Online":true,"TailscaleIPs":["100.100.0.3"]},
		"sharee":{"HostName":"usb-ssh-5555555522222222","OS":"windows","Online":true,"InNetworkMap":true,"ShareeNode":true,"TailscaleIPs":["100.100.0.4"]},
		"linux":{"HostName":"usb-ssh-1231231231231231","OS":"linux","Online":true,"InNetworkMap":true,"TailscaleIPs":["100.100.0.7"]},
		"invalid_host":{"HostName":"usb-ssh-1231231231231231-extra","OS":"windows","Online":true,"InNetworkMap":true,"TailscaleIPs":["100.100.0.8"]},
		"outside":{"HostName":"usb-ssh-8888888888888888","OS":"windows","Online":true,"InNetworkMap":true,"TailscaleIPs":["192.0.2.5","fd7a:115c:a1e0::9"]}
	}}`
	var status tailnetStatus
	if err := json.Unmarshal([]byte(fixtures), &status); err != nil {
		t.Fatal(err)
	}
	first := target{"usb-ssh-12345678abcdef01", netip.MustParseAddr("100.100.0.5")}
	second := target{"usb-ssh-87654321abcdef01", netip.MustParseAddr("100.100.0.6")}
	peers := visibleTargets(status)
	if !slices.Equal(peers, []target{first, second}) {
		t.Fatalf("selected unexpected visible peers: %+v", peers)
	}
	for _, selector := range []string{"", "abcdef01", "usb-ssh-12345678"} {
		if _, err := selectTarget(peers, selector); err == nil {
			t.Fatalf("accepted non-unique or non-exact selector %q", selector)
		}
	}
	got, err := selectTarget(peers, first.name)
	if err != nil || got != first {
		t.Fatalf("exact device selection failed: %+v %v", got, err)
	}
	for _, selector := range []string{"", first.code()} {
		if got, err := selectTarget([]target{first}, selector); err != nil || got != first {
			t.Fatalf("unique device selection failed: %+v %v", got, err)
		}
	}
}

func TestPromptTargetRetriesAmbiguousCodeAndKeepsInput(t *testing.T) {
	first := target{"usb-ssh-12345678abcdef01", netip.MustParseAddr("100.100.0.5")}
	second := target{"usb-ssh-87654321abcdef01", netip.MustParseAddr("100.100.0.6")}
	peers := []target{first, second}
	input := bufio.NewReader(strings.NewReader("abcdef01\nUSB-SSH-12345678ABCDEF01\nexit\n"))
	var output strings.Builder
	selected, err := promptTarget(input, &output, peers)
	if err != nil || selected != first || !strings.Contains(output.String(), "匹配到多台设备") {
		t.Fatalf("selection failed: %+v %v, output %q", selected, err, output.String())
	}
	if line, err := input.ReadString('\n'); err != nil || line != "exit\n" {
		t.Fatalf("shell input was lost: %q %v", line, err)
	}
}

func TestHostPinIsCompleteAndCreateOnly(t *testing.T) {
	key := fixturePublicKey(t)
	digest := sha256.Sum256(key.Marshal())
	name := fmt.Sprintf("usb-ssh-%x", digest[:8])
	pin, err := verifyHostPin(name, nil, key)
	if err != nil || pin.Fingerprint != ssh.FingerprintSHA256(key) {
		t.Fatalf("key identity did not validate: %+v %v", pin, err)
	}
	if _, err := verifyHostPin(name, nil, fixturePublicKey(t)); err == nil {
		t.Fatal("accepted a key that does not match the selected name")
	}
	path := filepath.Join(t.TempDir(), "hosts", name+".json")
	var group sync.WaitGroup
	for range 5 {
		group.Go(func() {
			if err := storeHostPin(path, pin); err != nil {
				t.Errorf("idempotent store failed: %v", err)
			}
		})
	}
	group.Wait()
	conflict := pin
	conflict.Fingerprint = "SHA256:wrong"
	if _, err := verifyHostPin(name, &conflict, key); err == nil {
		t.Fatal("accepted a mismatched full fingerprint")
	}
	if err := storeHostPin(path, conflict); err == nil {
		t.Fatal("overwrote an existing pin")
	}
	stored, err := loadHostPin(path, name)
	if err != nil || stored == nil || *stored != pin {
		t.Fatalf("persisted pin changed: %+v %v", stored, err)
	}
}

func fixturePublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
