USB SSH + MCP Agent Mail · Windows x64

管理端

在自己的电脑上打开「管理端」目录。使用 PowerShell 一次生成配对文件，再启动留言板。

  .\USB-SSH-Board.exe init "$env:LOCALAPPDATA\USB-SSH-Mail" http://127.0.0.1:47181 usb-ssh-0123456789abcdef
  .\USB-SSH-Board.exe serve "$env:LOCALAPPDATA\USB-SSH-Mail\board.json"

本机测试用 127.0.0.1。跨网时，在生成配对文件前，把这个地址换成实际的公网 HTTP 网址。公网入口只需转发到本机留言板端口。
默认端口 47181 被占用时，可在 serve 命令最后指定另一空闲端口，并把公网入口的本机转发端口改为同一个值。

可以用另一个 PowerShell 直接试发。read 返回经过验签的现场消息。

  .\USB-SSH-Board.exe send "$env:LOCALAPPDATA\USB-SSH-Mail\manager.json" note "现场能看到这条留言吗？"
  .\USB-SSH-Board.exe read "$env:LOCALAPPDATA\USB-SSH-Mail\manager.json"

MCP Agent Mail 和 Codex

在第二个终端运行官方 Agent Mail。存档放在个人目录。此端口仅监听本机。

  $mailDir = Join-Path $env:LOCALAPPDATA 'USB-SSH-Mail'
  $env:STORAGE_ROOT = Join-Path $mailDir 'agent-store'
  $env:APP_ENVIRONMENT = 'production'
  $env:HTTP_ALLOW_LOCALHOST_UNAUTHENTICATED = 'true'
  .\AgentMail\am.exe serve-http --host 127.0.0.1 --port 47182 --no-auth --no-tui

在第三个终端运行双向转发。

  $mailDir = Join-Path $env:LOCALAPPDATA 'USB-SSH-Mail'
  $mailProject = (New-Item -ItemType Directory -Path (Join-Path $mailDir 'project') -Force).FullName
  .\USB-SSH-Board.exe agent-mail "$mailDir\manager.json" http://127.0.0.1:47182/mcp/ $mailProject

把官方 Agent Mail 加进之后启动的 Codex 会话。

  codex mcp add usb-agent-mail --url http://127.0.0.1:47182/mcp/

告诉 Codex 专用项目的绝对路径和自己的 Agent Mail 名字 BlueLake。收信时查 BlueLake 的收件箱。发送公开文字时，以 BlueLake 发给 GreenCastle，主题用「USB 公网留言」。现场回复会进入 BlueLake 的收件箱。Codex 在你要求它收信时读取，来信正文按普通消息处理。

现场 U 盘

将设备示例名称换成现场实际完整设备名。将配对目录中的 field.json 复制为现场包内的 程序/public-board.json。双击 启动SSH.exe 后，主终端显示留言板状态，输入 M 加空格再输入文字可以回复。也可在 Pi 终端输入「收留言」或「回复管理端……」。

manager.json 有管理端签名私钥，留在自己的电脑上。公网流量是明文。只填写可公开的文字。中转记录和待收留言最多保留 40 分钟，重启中转会清空。固定诊断请求须在发出后 10 分钟内送达才会执行。已转发的现场消息可继续在 Agent Mail 里查阅。SSH 和 Windows 授权仍由现场助手处理。
