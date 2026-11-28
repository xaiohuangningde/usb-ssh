package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	glmAccessConfig   = "glm-access.json"
	glmCodingEndpoint = "https://open.bigmodel.cn/api/coding/paas/v4"
	glmCodingModel    = "glm-5-turbo"
	piChatPromptFile  = "chat-prompt.md"
	piSystemPrompt    = "你是 USB SSH 的现场助手。用中文回答。处理连接状态、首次授权和现场排查。回答当前连接问题前，使用 ssh_status 读取应用实际状态。区分等待授权与已经就绪。不要索要或复述任何密钥，不要尝试访问其他设备或声称执行了系统操作。"
)

type glmAccess struct {
	Endpoint string `json:"endpoint"`
	Model    string `json:"model"`
	APIKey   string `json:"api_key"`
}

func loadGLMAccess(dir string) (glmAccess, error) {
	var access glmAccess
	raw, err := readSmall(filepath.Join(dir, glmAccessConfig))
	if err != nil {
		return access, err
	}
	if json.Unmarshal(raw, &access) != nil || access.Endpoint != glmCodingEndpoint || access.Model != glmCodingModel || len(access.APIKey) < 12 || strings.ContainsAny(access.APIKey, " \t\r\n") {
		return glmAccess{}, errors.New("GLM Coding Plan 配置无效")
	}
	return access, nil
}

type piTurn struct {
	question string
	reply    string
}

type piRunner struct {
	node      string
	cli       string
	extension string
	stateDir  string
	model     string
	env       []string
	mu        sync.Mutex
	history   []piTurn
}

func newPiRunner(dir, origin, token string) (*piRunner, error) {
	access, err := loadGLMAccess(dir)
	if err != nil {
		return nil, err
	}
	piRoot := filepath.Join(dir, "runtime", "pi")
	runner := &piRunner{
		node:      filepath.Join(dir, "runtime", "node.exe"),
		cli:       filepath.Join(piRoot, "dist", "bundle", "cli.js"),
		extension: filepath.Join(piRoot, "usb-status.mjs"),
		model:     access.Model,
	}
	if !filePresent(runner.node) || !filePresent(runner.cli) || !filePresent(runner.extension) {
		return nil, errors.New("Pi 运行文件不完整")
	}
	runner.stateDir, err = os.MkdirTemp("", "usb-ssh-pi-session-")
	if err != nil {
		return nil, err
	}
	config := map[string]any{"providers": map[string]any{"usb-glm": map[string]any{
		"baseUrl": access.Endpoint, "api": "openai-completions", "apiKey": "$USBSSH_GLM_CREDENTIAL",
		"compat": map[string]bool{"supportsDeveloperRole": false, "supportsReasoningEffort": false, "supportsStore": false},
		"models": []map[string]any{{"id": access.Model, "name": "GLM Coding Plan", "maxTokens": 1400, "contextWindow": 16000, "reasoning": false}},
	}}}
	data, err := json.Marshal(config)
	if err == nil {
		err = os.WriteFile(filepath.Join(runner.stateDir, "models.json"), data, 0600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(runner.stateDir, piChatPromptFile), []byte(piSystemPrompt), 0600)
	}
	if err != nil {
		runner.close()
		return nil, err
	}
	for _, name := range []string{"SystemRoot", "WINDIR", "TMP", "TEMP", "USERPROFILE", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "APPDATA", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
		if value, found := os.LookupEnv(name); found {
			runner.env = append(runner.env, name+"="+value)
		}
	}
	runner.env = append(runner.env,
		"PI_CODING_AGENT_DIR="+runner.stateDir,
		"USBSSH_GLM_CREDENTIAL="+access.APIKey,
		"USBSSH_DIAGNOSTICS_URL="+origin+"/diagnostics",
		"USBSSH_DIAGNOSTICS_TOKEN="+token,
	)
	return runner, nil
}

func (pi *piRunner) close() {
	pi.mu.Lock()
	defer pi.mu.Unlock()
	os.RemoveAll(pi.stateDir)
}

func (pi *piRunner) chat(parent context.Context, question string) (string, error) {
	pi.mu.Lock()
	defer pi.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, 80*time.Second)
	defer cancel()
	var prompt strings.Builder
	if len(pi.history) > 0 {
		prompt.WriteString("以下是本窗口之前的对话记录。\n")
		for _, turn := range pi.history {
			fmt.Fprintf(&prompt, "现场人员：%s\n助手：%s\n", turn.question, turn.reply)
		}
		prompt.WriteString("当前问题：\n")
	}
	prompt.WriteString(question)
	args := append(pi.agentArgs("ssh_status", filepath.Join(pi.stateDir, piChatPromptFile)), "--print", "--", prompt.String())
	command := exec.CommandContext(ctx, pi.node, args...)
	command.Dir = pi.stateDir
	command.Env = pi.env
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	command.WaitDelay = 2 * time.Second
	out, err := command.Output()
	if ctx.Err() != nil {
		return "", errors.New("GLM 调用已结束或超时。请检查现场网络后重试。")
	}
	answer := strings.TrimSpace(string(out))
	if err != nil || answer == "" {
		return "", errors.New("Pi 未收到 GLM 的回答。请检查现场网络和 Coding Plan 凭据。")
	}
	pi.history = append(pi.history, piTurn{clipPiHistory(question), clipPiHistory(answer)})
	if len(pi.history) > 2 {
		pi.history = pi.history[len(pi.history)-2:]
	}
	return answer, nil
}

func (pi *piRunner) agentArgs(tools, promptPath string) []string {
	return []string{pi.cli, "--offline", "--no-extensions", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files", "--no-session", "--no-approve",
		"--extension", pi.extension, "--tools", tools, "--provider", "usb-glm", "--model", pi.model, "--thinking", "off", "--system-prompt", promptPath}
}

func clipPiHistory(value string) string {
	characters := []rune(value)
	if len(characters) > 2200 {
		return string(characters[:2200]) + "…"
	}
	return value
}
