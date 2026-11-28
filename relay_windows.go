package main

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

func runRelay(ctx context.Context, cfg settings, targetHost ssh.Signer, ready func(), session func(bool)) error {
	dialer := net.Dialer{Timeout: 10 * time.Second}
	socket, err := dialer.DialContext(ctx, "tcp", cfg.Address)
	if err != nil {
		return fmt.Errorf("无法连接中转机: %w", err)
	}
	defer socket.Close()
	stopClose := context.AfterFunc(ctx, func() { socket.Close() })
	defer stopClose()
	if err := socket.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return err
	}
	clientConfig := &ssh.ClientConfig{
		User:              cfg.TunnelUser,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(cfg.tunnel)},
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if fingerprint := ssh.FingerprintSHA256(key); fingerprint != cfg.Fingerprint {
				return fmt.Errorf("中转机主机指纹不匹配（收到 %s）", fingerprint)
			}
			return nil
		},
	}
	conn, channels, requests, err := ssh.NewClientConn(socket, cfg.Address, clientConfig)
	if err != nil {
		return fmt.Errorf("中转 SSH 登录失败: %w", err)
	}
	client := ssh.NewClient(conn, channels, requests)
	listener, err := client.ListenTCP(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: cfg.ForwardPort})
	if err != nil {
		return fmt.Errorf("中转机拒绝端口 %d。检查转发权限及端口占用: %w", cfg.ForwardPort, err)
	}
	defer listener.Close()
	if err := socket.SetDeadline(time.Time{}); err != nil {
		return err
	}
	forwardContext, stopForward := context.WithCancel(ctx)
	var sessions sync.WaitGroup
	defer func() {
		stopForward()
		socket.Close()
		sessions.Wait()
	}()
	go keepRelayAlive(forwardContext, client, socket)
	ready()
	active := make(chan struct{}, 1)
	for {
		forwarded, err := listener.Accept()
		if err != nil {
			return fmt.Errorf("中转连接已断开: %w", err)
		}
		select {
		case active <- struct{}{}:
			sessions.Go(func() {
				defer func() { <-active }()
				defer forwarded.Close()
				serveSSH(forwardContext, forwarded, targetHost, cfg.controller, session, nil)
			})
		default:
			forwarded.Close()
		}
	}
}

func keepRelayAlive(ctx context.Context, client *ssh.Client, socket net.Conn) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			timeout := time.AfterFunc(10*time.Second, func() { socket.Close() })
			_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
			timeout.Stop()
			if err != nil {
				socket.Close()
				return
			}
		}
	}
}
