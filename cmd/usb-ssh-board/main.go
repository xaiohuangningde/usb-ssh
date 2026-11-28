package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"usb-ssh/internal/mailbox"
	"usb-ssh/internal/sshwire"
)

const defaultBoardPort = 47181

const page = `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>USB SSH 留言板</title><style>body{max-width:50rem;margin:2rem auto;padding:0 1rem;font:16px system-ui}pre{white-space:pre-wrap;overflow-wrap:anywhere}</style>
<h1>USB SSH 留言板</h1><p>公开的短时记录。用管理端终端发留言或诊断任务。</p><pre id="entries" aria-live="polite"></pre>
<script>
async function update(){const node=document.getElementById('entries');try{const responses=await Promise.all(['manager','field'].map(to=>fetch('/v1/messages?to='+to)));for(const r of responses){if(!r.ok)throw Error();}
const lists=await Promise.all(responses.map(r=>r.json()));node.textContent=lists.flatMap(x=>x||[]).sort((a,b)=>a.issued_unix-b.issued_unix).map(m=>new Date(m.issued_unix*1000).toLocaleTimeString()+' '+m.from+' / '+m.kind+(m.text?'  '+m.text:'')).join('\n')||'暂无留言';}
catch{node.textContent='暂时无法读取留言。';}}
async function poll(){await update();setTimeout(poll,4000);}poll();</script></html>`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "init":
		if len(args) != 4 {
			return usage()
		}
		return initialize(args[1], args[2], args[3])
	case "serve":
		if len(args) < 2 || len(args) > 3 {
			return usage()
		}
		port := defaultBoardPort
		if len(args) == 3 {
			var err error
			port, err = strconv.Atoi(args[2])
			if err != nil || port < 1024 || port > 65535 {
				return errors.New("请输入 1024 到 65535 之间的本地端口")
			}
		}
		return serve(args[1], port)
	case "send", "read":
		return manage(args)
	case "agent-mail":
		if len(args) != 4 {
			return usage()
		}
		return serveAgentMail(args[1:])
	}
	return usage()
}

func usage() error {
	return errors.New("用法：USB-SSH-Board.exe init <新配对目录> <http://公网地址> <设备完整名>\n" +
		"      USB-SSH-Board.exe serve <board.json> [本地端口，默认 47181]\n" +
		"      USB-SSH-Board.exe send <manager.json> status|network|retry|note [留言]\n" +
		"      USB-SSH-Board.exe read <manager.json>\n" +
		"      USB-SSH-Board.exe agent-mail <manager.json> <http://127.0.0.1:端口/mcp/> <专用绝对项目路径>")
}

func initialize(dir, endpoint, device string) error {
	if !sshwire.ValidDeviceName(device) {
		return errors.New("请输入以 usb-ssh- 开头的完整设备名")
	}
	server, manager, field, err := mailbox.NewPair(endpoint)
	if err != nil {
		return err
	}
	field.Device = device
	if err := os.Mkdir(dir, 0700); err != nil {
		return fmt.Errorf("请选择尚未创建的配对目录: %w", err)
	}
	for _, item := range []struct {
		name  string
		value any
	}{{"board.json", server}, {"manager.json", manager}, {"field.json", field}} {
		content, err := json.MarshalIndent(item.value, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, item.name), content, 0600); err != nil {
			return err
		}
	}
	fmt.Println("已生成中转公钥配置和两端各自的配对文件。")
	return nil
}

func serve(configPath string, port int) error {
	var config mailbox.ServerConfig
	if err := mailbox.LoadConfig(configPath, &config); err != nil {
		return err
	}
	manager, err := mailbox.DecodePublicKey(config.ManagerKey)
	if err != nil {
		return err
	}
	field, err := mailbox.DecodePublicKey(config.FieldKey)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, page)
	})
	mux.Handle("/", mailbox.NewHandler(config.Pair, manager, field))
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("留言板无法使用本地端口 %d: %w", port, err)
	}
	defer listener.Close()
	server := http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 8 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	fmt.Printf("留言板就绪 http://%s\n", listener.Addr())
	return server.Serve(listener)
}

func manage(args []string) error {
	if len(args) < 2 || (args[0] == "read" && len(args) != 2) || (args[0] == "send" && len(args) < 3) {
		return usage()
	}
	var config mailbox.ClientConfig
	if err := mailbox.LoadConfig(args[1], &config); err != nil {
		return err
	}
	client, err := mailbox.OpenClient(config, "manager")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if args[0] == "read" {
		messages, err := client.Read(ctx)
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(messages)
	}
	message, err := client.Draft(args[2], strings.Join(args[3:], " "), "")
	if err != nil {
		return err
	}
	if err := client.Publish(ctx, message); err != nil {
		return err
	}
	fmt.Println(message.ID)
	return nil
}
