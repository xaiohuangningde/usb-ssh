package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"usb-ssh/internal/mailbox"
	"usb-ssh/internal/sshwire"
)

const publicBoardConfig = "public-board.json"

type fieldBoard struct {
	client    *mailbox.Client
	stateFile string
	lock      windows.Handle
	seen      map[string]int64
	mu        sync.Mutex
	notes     []string
}

func openFieldBoard(dir string) (*fieldBoard, error) {
	var config mailbox.ClientConfig
	if err := mailbox.LoadConfig(filepath.Join(dir, publicBoardConfig), &config); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !sshwire.ValidDeviceName(config.Device) {
		return nil, errors.New("需为本机配置独立留言板")
	}
	device, err := localTailnetDevice(dir)
	if err != nil {
		return nil, err
	}
	if config.Device != device {
		return nil, fmt.Errorf("配对属于其他设备，本机 %s 需要独立留言板", device)
	}
	client, err := mailbox.OpenClient(config, "field")
	if err != nil {
		return nil, err
	}
	appData, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	stateDir := filepath.Join(appData, "USB SSH", "board", client.PairID())
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	lock, err := lockProfile(stateDir)
	if err != nil {
		return nil, err
	}
	board := &fieldBoard{client: client, stateFile: filepath.Join(stateDir, "seen.json"), lock: lock, seen: make(map[string]int64)}
	data, err := readSmall(board.stateFile)
	if errors.Is(err, os.ErrNotExist) {
		return board, nil
	}
	if err != nil || json.Unmarshal(data, &board.seen) != nil || board.seen == nil {
		board.close()
		return nil, errors.New("留言板消息记录无法读取，已暂停公网操作")
	}
	return board, nil
}

func (board *fieldBoard) close() { windows.CloseHandle(board.lock) }

func (board *fieldBoard) claim(message mailbox.Message) (bool, error) {
	if _, exists := board.seen[message.ID]; exists {
		return false, nil
	}
	cutoff := time.Now().Add(-mailbox.MessageLifetime).Unix()
	for id, issued := range board.seen {
		if issued < cutoff {
			delete(board.seen, id)
		}
	}
	if len(board.seen) >= 512 {
		return false, errors.New("短期消息记录已满")
	}
	board.seen[message.ID] = message.IssuedUnix
	data, err := json.Marshal(board.seen)
	if err == nil {
		err = writeBoardState(board.stateFile, data)
	}
	if err != nil {
		delete(board.seen, message.ID)
		return false, err
	}
	return true, nil
}

func writeBoardState(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), "seen-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (board *fieldBoard) poll(ctx context.Context, field *fieldState) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	var reachable bool
	var reported bool
	var pending []mailbox.Message
	for ctx.Err() == nil {
		items, err := board.client.Read(ctx)
		if !reported || reachable != (err == nil) {
			reported, reachable = true, err == nil
			if reachable {
				fmt.Println("[留言板] 公网连接就绪。")
			} else if ctx.Err() == nil {
				fmt.Println("[留言板] 暂时连不上配置的地址，将自动重试。")
			}
		}
		for _, item := range items {
			if ctx.Err() != nil || len(pending) >= 24 {
				break
			}
			fresh, err := board.claim(item)
			if err != nil {
				fmt.Println("[留言板] 无法保存消息记录，本次未执行该消息。")
				break
			}
			if !fresh {
				continue
			}
			if item.Kind == "note" {
				board.addNote(item.Text)
				fmt.Printf("[留言板] 管理端留言 %q\n", item.Text)
				continue
			}
			result := boardAction(ctx, field, item.Kind)
			if result == "" {
				continue
			}
			response, err := board.client.Draft("result", result, item.ID)
			if err == nil {
				pending = append(pending, response)
			}
			fmt.Printf("[留言板] 已处理 %s\n", item.Kind)
		}
		queued := pending[:0]
		for _, item := range pending {
			if time.Since(time.Unix(item.IssuedUnix, 0)) >= mailbox.MessageLifetime {
				continue
			}
			if err := board.client.Publish(ctx, item); err != nil {
				queued = append(queued, item)
			}
		}
		pending = queued
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func boardAction(ctx context.Context, field *fieldState, task string) string {
	switch task {
	case "status":
		phase := field.snapshot().Phase
		switch phase {
		case "连接中", "等待授权", "等待审批", "已就绪", "SSH 会话中", "SSH 启动失败":
			return "SSH 状态：" + phase
		default:
			return "SSH 状态：未知。"
		}
	case "network":
		check := checkFieldNetwork(ctx)
		return fmt.Sprintf("固定端点出站 TCP 443：Tailscale=%t，GLM=%t。", check["tailscale_tcp_443"], check["glm_tcp_443"])
	case "retry":
		return field.requestRetry()
	default:
		return ""
	}
}

func (board *fieldBoard) addNote(text string) {
	board.mu.Lock()
	defer board.mu.Unlock()
	board.notes = append(board.notes, text)
	if len(board.notes) > 12 {
		board.notes = board.notes[1:]
	}
}

func (board *fieldBoard) inbox() []string {
	board.mu.Lock()
	defer board.mu.Unlock()
	return append([]string{}, board.notes...)
}

func (board *fieldBoard) sendNote(ctx context.Context, text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("留言不能为空")
	}
	message, err := board.client.Draft("note", text, "")
	if err != nil {
		return err
	}
	return board.client.Publish(ctx, message)
}
