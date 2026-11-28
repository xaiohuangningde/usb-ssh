package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const adminSessionFlag = "--admin-ssh"

func runAdministrativeSSH(dir string) error {
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		input := bufio.NewScanner(os.Stdin)
		for input.Scan() {
			command := strings.TrimSpace(input.Text())
			if command == "" || strings.EqualFold(command, "q") {
				cancel()
				return
			}
			fmt.Println("Q + Enter 结束管理员访问。")
		}
	}()
	fmt.Println("USB SSH · 管理员会话")
	fmt.Println("通过配置公钥登录的 SSH 命令将以 Windows 管理员权限执行。")
	fmt.Println("按 Enter 或关闭此窗口，结束管理员访问。")
	if err := startTailnet(ctx, dir); err != nil {
		fmt.Fprintf(os.Stderr, "\n管理员 SSH 未启动：%v\n输入 Q 后按 Enter 关闭。\n", err)
		select {
		case <-ctx.Done():
		case <-inputDone:
		}
		return err
	}
	return nil
}
