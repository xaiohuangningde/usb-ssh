package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestPiCommandTimeoutPreservesUnknownOutcome(t *testing.T) {
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	execSeen := make(chan struct{})
	go func() {
		wire, err := listener.Accept()
		if err != nil {
			return
		}
		defer wire.Close()
		config := &ssh.ServerConfig{NoClientAuth: true}
		config.AddHostKey(hostKey)
		connection, channels, requests, err := ssh.NewServerConn(wire, config)
		if err != nil {
			return
		}
		defer connection.Close()
		go ssh.DiscardRequests(requests)
		incoming, opened := <-channels
		if !opened {
			return
		}
		channel, sessionRequests, err := incoming.Accept()
		if err != nil {
			return
		}
		defer channel.Close()
		for request := range sessionRequests {
			if request.Type == "exec" {
				_ = request.Reply(true, nil)
				close(execSeen)
			}
		}
	}()
	client, err := ssh.Dial("tcp4", listener.Addr().String(), &ssh.ClientConfig{
		User: "fixture", HostKeyCallback: ssh.FixedHostKey(hostKey.PublicKey()), Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() {
		select {
		case <-execSeen:
			cancel()
		case <-ctx.Done():
		}
	}()
	err = runBoundedPiCommand(ctx, client, "pi-task-id fixture", "查询任务回执。", io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "结果未知") || !strings.Contains(err.Error(), "查询任务回执") {
		t.Fatalf("expected unknown outcome and lookup guidance after exec, got %v", err)
	}
}
