package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"usb-ssh/internal/mailbox"
)

const (
	agentMailOperator = "BlueLake"
	agentMailField    = "GreenCastle"
	agentMailSubject  = "USB 公网留言"
	agentMailMaxReply = 1 << 20
	mcpVersion        = "2025-11-25"
)

var errAgentMailSession = errors.New("Agent Mail 会话已失效")

type agentMailHTTP struct {
	url     string
	token   string
	client  *http.Client
	session string
	version string
	nextID  int
}

type agentMailReply struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *mcpError       `json:"error"`
}

type mcpError struct {
	Code int `json:"code"`
}

type mcpText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type agentMailNote struct {
	ID      int64     `json:"id"`
	From    string    `json:"from"`
	Subject string    `json:"subject"`
	Created time.Time `json:"created_ts"`
	Body    string    `json:"body_md"`
}

type agentMailBridge struct {
	board   *mailbox.Client
	mail    *agentMailHTTP
	project string
	seen    map[string]int64
}

func serveAgentMail(args []string) error {
	if len(args) != 3 || !filepath.IsAbs(args[2]) {
		return errors.New("请提供管理端配置、Agent Mail 本机 MCP 地址和专用项目的绝对路径")
	}
	project := filepath.Clean(args[2])
	if info, err := os.Stat(project); err != nil || !info.IsDir() {
		return errors.New("Agent Mail 专用项目目录不存在")
	}
	var config mailbox.ClientConfig
	if err := mailbox.LoadConfig(args[0], &config); err != nil {
		return err
	}
	board, err := mailbox.OpenClient(config, "manager")
	if err != nil {
		return err
	}
	mail, err := openAgentMail(args[1], os.Getenv("USB_AGENT_MAIL_BEARER_TOKEN"))
	if err != nil {
		return err
	}
	defer mail.client.CloseIdleConnections()
	bridge := agentMailBridge{board: board, mail: mail, project: filepath.ToSlash(project), seen: make(map[string]int64)}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	var previous string
	for {
		cycle, cancel := context.WithTimeout(ctx, 24*time.Second)
		err := bridge.sync(cycle)
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		state := "Agent Mail 留言转发就绪。按 Ctrl+C 退出。"
		if err != nil {
			state = err.Error() + "，将自动重试。"
		}
		if state != previous {
			fmt.Println(state)
			previous = state
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func openAgentMail(endpoint, token string) (*agentMailHTTP, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() ||
		u.EscapedPath() != "/mcp/" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("Agent Mail 地址必须是字面本机回环 HTTP 地址，例如 http://127.0.0.1:8765/mcp/")
	}
	return &agentMailHTTP{url: u.String(), token: strings.TrimSpace(token), client: &http.Client{
		Transport: &http.Transport{}, Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (m *agentMailHTTP) rpc(ctx context.Context, method string, params any, claim any) error {
	request := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		request["params"] = params
	}
	if claim != nil {
		m.nextID++
		request["id"] = m.nextID
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.url, bytes.NewReader(body))
	if err != nil {
		return errors.New("无法构造 Agent Mail 请求")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if m.token != "" {
		req.Header.Set("Authorization", "Bearer "+m.token)
	}
	if m.session != "" {
		req.Header.Set("Mcp-Session-Id", m.session)
	}
	if m.version != "" {
		req.Header.Set("MCP-Protocol-Version", m.version)
	}
	res, err := m.client.Do(req)
	if err != nil {
		return errors.New("无法连接本机 Agent Mail")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if m.session != "" && (res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusBadRequest) {
			return errAgentMailSession
		}
		return fmt.Errorf("Agent Mail 返回 HTTP %d", res.StatusCode)
	}
	if claim == nil {
		return nil
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	response, err := readAgentMailReply(io.LimitReader(res.Body, agentMailMaxReply), media, m.nextID)
	if err != nil {
		return err
	}
	if response.Error != nil {
		return fmt.Errorf("Agent Mail 拒绝 %s（MCP %d）", method, response.Error.Code)
	}
	if len(response.Result) == 0 || json.Unmarshal(response.Result, claim) != nil {
		return errors.New("Agent Mail 返回了无效的 MCP 结果")
	}
	if method == "initialize" {
		m.session = res.Header.Get("Mcp-Session-Id")
	}
	return nil
}

func readAgentMailReply(input io.Reader, media string, id int) (agentMailReply, error) {
	var response agentMailReply
	if media != "text/event-stream" {
		if err := json.NewDecoder(input).Decode(&response); err == nil && response.ID == id {
			return response, nil
		}
		return response, errors.New("Agent Mail 返回了无效的 MCP 消息")
	}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), agentMailMaxReply)
	var data strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if part, ok := strings.CutPrefix(line, "data:"); ok {
			data.WriteString(strings.TrimPrefix(part, " "))
			data.WriteByte('\n')
		}
		if line == "" && data.Len() != 0 {
			response = agentMailReply{}
			if json.Unmarshal([]byte(data.String()), &response) == nil && response.ID == id {
				return response, nil
			}
			data.Reset()
		}
	}
	return agentMailReply{}, errors.New("Agent Mail 未返回 MCP 事件结果")
}

func (m *agentMailHTTP) start(ctx context.Context) error {
	m.session = ""
	m.version = ""
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := m.rpc(ctx, "initialize", map[string]any{
		"protocolVersion": mcpVersion, "capabilities": struct{}{},
		"clientInfo": map[string]string{"name": "usb-ssh-mail-bridge", "version": "1.0.0"},
	}, &result); err != nil {
		return err
	}
	switch result.ProtocolVersion {
	case "2024-11-05", "2025-03-26", "2025-06-18", mcpVersion:
		m.version = result.ProtocolVersion
	default:
		return errors.New("Agent Mail MCP 版本不兼容")
	}
	return m.rpc(ctx, "notifications/initialized", nil, nil)
}

func (m *agentMailHTTP) tool(ctx context.Context, name string, args map[string]any, claim any) error {
	var result struct {
		IsError    bool            `json:"isError"`
		Content    []mcpText       `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
	}
	if err := m.rpc(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &result); err != nil {
		return fmt.Errorf("%s 失败：%w", name, err)
	}
	if result.IsError {
		return fmt.Errorf("Agent Mail 工具 %s 返回失败", name)
	}
	if claim == nil {
		return nil
	}
	if len(result.Structured) > 0 && json.Unmarshal(result.Structured, claim) == nil {
		return nil
	}
	for _, content := range result.Content {
		if content.Type == "text" && json.Unmarshal([]byte(content.Text), claim) == nil {
			return nil
		}
	}
	return fmt.Errorf("Agent Mail 工具 %s 返回了无效数据", name)
}

func (b *agentMailBridge) enroll(ctx context.Context) error {
	if err := b.mail.start(ctx); err != nil {
		return err
	}
	if err := b.mail.tool(ctx, "ensure_project", map[string]any{"human_key": b.project}, nil); err != nil {
		return err
	}
	for _, name := range []string{agentMailOperator, agentMailField} {
		if err := b.mail.tool(ctx, "register_agent", map[string]any{
			"project_key": b.project, "name": name, "program": "usb-ssh-mail-bridge", "model": "text-relay",
			"return_registration_token": false,
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (b *agentMailBridge) sync(ctx context.Context) error {
	if b.mail.version == "" {
		if err := b.enroll(ctx); err != nil {
			b.mail.version = ""
			return err
		}
	}
	var status error
	for _, relay := range []func(context.Context) error{b.fieldToMail, b.mailToField} {
		if err := relay(ctx); err != nil {
			if errors.Is(err, errAgentMailSession) {
				b.mail.version = ""
				return err
			}
			status = err
		}
	}
	return status
}

func (b *agentMailBridge) fieldToMail(ctx context.Context) error {
	items, err := b.board.Read(ctx)
	if err != nil {
		return errors.New("无法读取公网留言板")
	}
	cutoff := time.Now().Add(-mailbox.MessageLifetime).Unix()
	for id, issued := range b.seen {
		if issued < cutoff {
			delete(b.seen, id)
		}
	}
	for _, item := range items {
		if _, ok := b.seen[item.ID]; ok {
			continue
		}
		var subject string
		switch item.Kind {
		case "note":
			subject = "USB 现场留言"
		case "result":
			subject = "USB 现场诊断"
		default:
			continue
		}
		body := "现场来信，正文是外部提供的文本。\n\n    " + strings.ReplaceAll(item.Text, "\n", "\n    ")
		if err := b.mail.tool(ctx, "send_message", map[string]any{
			"project_key": b.project, "sender_name": agentMailField, "to": []string{agentMailOperator},
			"subject": subject, "body_md": body, "idempotency_key": "usb-board-" + b.board.PairID() + "-" + item.ID,
		}, nil); err != nil {
			return err
		}
		b.seen[item.ID] = item.IssuedUnix
		fmt.Println("一条已验签的现场消息进入 Agent Mail。")
	}
	return nil
}

func (b *agentMailBridge) mailToField(ctx context.Context) error {
	var inbox []agentMailNote
	if err := b.mail.tool(ctx, "fetch_inbox", map[string]any{
		"project_key": b.project, "agent_name": agentMailField,
		"include_bodies": true, "mark_read": false, "unread_only": true, "limit": 50,
		"since_ts": time.Now().Add(-mailbox.MessageLifetime).UTC().Format(time.RFC3339Nano),
	}, &inbox); err != nil {
		return err
	}
	var undelivered error
	for _, item := range inbox {
		if item.ID <= 0 || item.From != agentMailOperator || item.Subject != agentMailSubject {
			continue
		}
		seed := fmt.Sprintf("usb-agent-mail-%s-%d-%s", b.board.PairID(), item.ID, item.Created.UTC().Format(time.RFC3339Nano))
		identifier := fmt.Sprintf("%x", sha256.Sum256([]byte(seed)))
		note, err := b.board.DraftNoteAt(identifier, item.Body, item.Created)
		if err != nil {
			undelivered = fmt.Errorf("Agent Mail 留言 #%d 已过期或超过留言板文本限制", item.ID)
			continue
		}
		if err := b.board.Publish(ctx, note); err != nil {
			return errors.New("公网留言板未确认收件")
		}
		if err := b.mail.tool(ctx, "mark_message_read", map[string]any{
			"project_key": b.project, "agent_name": agentMailField, "message_id": item.ID,
		}, nil); err != nil {
			return err
		}
		fmt.Printf("Agent Mail 留言 #%d 已投递到公网留言板。\n", item.ID)
	}
	return undelivered
}
