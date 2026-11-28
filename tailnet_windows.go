package main

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/tsnet"
	"tailscale.com/types/logger"
)

const tailnetSSHPort = 47180

type tailnetOptions struct {
	StateDir   string
	Hostname   string
	AuthKey    string
	ControlURL string
}

type tailnetUpdate struct {
	State         string
	EnrollmentURL string
	Address       string
}

func runTailnet(parent context.Context, cfg tailnetOptions, onUpdate func(tailnetUpdate), serve func(context.Context, net.Conn)) error {
	server := &tsnet.Server{
		Dir: cfg.StateDir, Hostname: cfg.Hostname, AuthKey: cfg.AuthKey,
		ControlURL: cfg.ControlURL, UserLogf: logger.Discard,
	}
	defer server.Close()
	ctx, stop := context.WithCancel(parent)
	var tasks sync.WaitGroup
	defer func() {
		stop()
		tasks.Wait()
	}()
	client, err := server.LocalClient()
	if err != nil {
		return fmt.Errorf("Tailscale 节点启动失败: %w", err)
	}
	var listening atomic.Bool
	tasks.Go(func() { observeTailnet(ctx, client, &listening, onUpdate) })
	if _, err := server.Up(ctx); err != nil {
		return fmt.Errorf("Tailscale 接入失败: %w", err)
	}
	listener, err := server.Listen("tcp", ":"+strconv.Itoa(tailnetSSHPort))
	if err != nil {
		return fmt.Errorf("无法监听 Tailscale 私网 SSH 端口 %d（%w）", tailnetSSHPort, err)
	}
	defer listener.Close()
	stopAccept := context.AfterFunc(ctx, func() { listener.Close() })
	defer stopAccept()
	listening.Store(true)
	active := make(chan struct{}, 1)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		select {
		case active <- struct{}{}:
			tasks.Go(func() {
				defer func() { <-active }()
				defer conn.Close()
				stopConn := context.AfterFunc(ctx, func() { conn.Close() })
				defer stopConn()
				serve(ctx, conn)
			})
		default:
			conn.Close()
		}
	}
}

func observeTailnet(ctx context.Context, client *local.Client, listening *atomic.Bool, onUpdate func(tailnetUpdate)) {
	var previous tailnetUpdate
	ticker := time.NewTicker(600 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		statusCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		status, err := client.StatusWithoutPeers(statusCtx)
		cancel()
		if err == nil {
			update := tailnetUpdate{State: status.BackendState, EnrollmentURL: status.AuthURL}
			if listening.Load() && status.BackendState == "Running" {
				if status.Self != nil && status.CurrentTailnet != nil && status.CurrentTailnet.MagicDNSEnabled {
					update.Address = strings.TrimSuffix(status.Self.DNSName, ".")
				}
				if update.Address == "" && len(status.TailscaleIPs) > 0 {
					update.Address = status.TailscaleIPs[0].String()
				}
			}
			if update != previous {
				previous = update
				onUpdate(update)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
