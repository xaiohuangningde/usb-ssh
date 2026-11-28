package main

import (
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"usb-ssh/internal/sshwire"
)

const (
	piTaskMaxBytes     = 2048
	piTaskPollTTL      = 8 * time.Second
	piTaskReceiptLimit = 128
)

type fieldPiTask struct {
	ID        uint64 `json:"id"`
	Text      string `json:"text"`
	requestID string
}

type fieldPiReceipt struct {
	serial uint64
	digest [32]byte
	state  piReceiptState
}

type piReceiptState uint8

const (
	piReceiptQueued piReceiptState = iota
	piReceiptStarted
	piReceiptLost
)

type fieldPiTasks struct {
	mu       sync.Mutex
	serial   uint64
	lastPoll time.Time
	pending  *fieldPiTask
	receipts map[string]fieldPiReceipt
	stopped  bool
}

func (field *fieldState) queuePiTask(text string) error {
	return field.queuePiTaskWithID("", text)
}

func (field *fieldState) queuePiTaskWithID(id, text string) error {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > piTaskMaxBytes || !utf8.ValidString(text) {
		return errors.New("请输入有效的 Pi 任务，最多 2048 字节")
	}
	for _, ch := range text {
		if unicode.IsControl(ch) && ch != '\n' && ch != '\r' && ch != '\t' {
			return errors.New("Pi 任务包含无效的控制字符")
		}
	}
	queue := &field.piTasks
	queue.mu.Lock()
	defer queue.mu.Unlock()
	digest := sha256.Sum256([]byte(text))
	if id != "" {
		if !sshwire.ValidTaskID(id) {
			return errors.New("Pi 任务编号无效")
		}
		if existing, ok := queue.receipts[id]; ok {
			if existing.digest != digest {
				return errors.New("该任务编号已有其他任务")
			}
			return nil
		}
	}
	if time.Since(queue.lastPoll) > piTaskPollTTL {
		return errors.New("Pi 终端尚未就绪，请保持现场 Pi 窗口打开")
	}
	if queue.pending != nil {
		return errors.New("已有一个 Pi 任务等待接收")
	}
	queue.serial++
	queue.pending = &fieldPiTask{ID: queue.serial, Text: text, requestID: id}
	if id != "" {
		if queue.receipts == nil {
			queue.receipts = make(map[string]fieldPiReceipt)
		}
		if len(queue.receipts) >= piTaskReceiptLimit {
			oldestID, oldest := id, queue.serial
			for existingID, receipt := range queue.receipts {
				if receipt.serial < oldest {
					oldestID, oldest = existingID, receipt.serial
				}
			}
			delete(queue.receipts, oldestID)
		}
		queue.receipts[id] = fieldPiReceipt{serial: queue.serial, digest: digest}
	}
	return nil
}

func (queue *fieldPiTasks) receipt(id string) string {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if receipt, ok := queue.receipts[id]; ok {
		switch receipt.state {
		case piReceiptStarted:
			return "Pi 已接收，执行结果以现场 Pi 输出为准。"
		case piReceiptLost:
			return "现场 Pi 已退出，任务结果未知。"
		default:
			return "Pi 任务已排队。"
		}
	}
	return "当前现场进程没有该任务的回执。"
}

func (queue *fieldPiTasks) poll() *fieldPiTask {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if queue.stopped {
		return nil
	}
	queue.lastPoll = time.Now()
	return queue.pending
}

func (queue *fieldPiTasks) acknowledge(id uint64) {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if queue.pending != nil && queue.pending.ID == id {
		if requestID := queue.pending.requestID; requestID != "" {
			receipt := queue.receipts[requestID]
			receipt.state = piReceiptStarted
			queue.receipts[requestID] = receipt
		}
		queue.pending = nil
	}
}

func (queue *fieldPiTasks) resetPiPoll() {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	queue.stopped = true
	queue.lastPoll = time.Time{}
	if queue.pending != nil && queue.pending.requestID != "" {
		id := queue.pending.requestID
		receipt := queue.receipts[id]
		receipt.state = piReceiptLost
		queue.receipts[id] = receipt
	}
	queue.pending = nil
}

func (queue *fieldPiTasks) resumePiPoll() {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	queue.stopped = false
}
