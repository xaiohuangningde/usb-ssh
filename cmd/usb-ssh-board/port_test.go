package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"usb-ssh/internal/mailbox"
)

func TestServeReportsOccupiedPort(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	config, _, _, err := mailbox.NewPair("http://127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "board.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := serve(path, port); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("本地端口 %d", port)) {
		t.Fatalf("expected a message naming occupied port %d, got %v", port, err)
	}
}
