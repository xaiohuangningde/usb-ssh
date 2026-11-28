# USB SSH

在运行中的 Windows x64 上从 U 盘启动 SSH。现场终端显示设备码，管理端用设备码连接。[下载 Windows x64 ZIP](https://github.com/xaiohuangningde/usb-ssh/releases/latest)

```text
USB SSH
R 重连   P 重开 Pi   Q 退出   （输入后回车）
[SSH] 连接中   设备码 abcdef01
[SSH] 已就绪。请保持窗口打开。
```

设备获准入网并显示「已就绪」后，在管理端连接。

```powershell
.\管理端\USB-SSH-Connect.exe abcdef01
```

## 设计亮点

- **`check` 核对设备身份。** 8 位设备码取自 SSH 主机公钥的 SHA-256。连接器用它定位 Tailscale 设备，在一次握手中核对身份并保存完整公钥。现场只需报设备码。
- **`task` 投递，`task-status` 查回执。** 管理端通过已认证的 SSH 向现场 Pi 投递任务，凭编号查是否排队或已接收。现场终端显示工具调用和执行结果。
- **`P` 重开 Pi，`Q` 结束访问。** Pi 退出后按 `P` 再回车就能重开，SSH 会话可以继续。现场按 `Q` 再回车结束访问。

## 使用

1. 解压 Windows x64 发布包。管理电脑登录 Tailscale，在本机生成 SSH 密钥。把公钥复制为 U 盘里的 `程序/controller.pub`。私钥留在管理电脑。
2. 现场双击 `启动SSH.exe`。首次入网可以按终端提示完成授权，或提前在 `程序/tailscale-auth.key` 填入给这台电脑的入网密钥。需要审批的设备由管理员批准。
3. 把示例中的 `abcdef01` 换成现场终端显示的设备码，再运行连接命令。

```powershell
New-Item -ItemType Directory -Force (Join-Path $env:USERPROFILE '.ssh')
ssh-keygen -t ed25519 -f (Join-Path $env:USERPROFILE '.ssh/id_usb_ssh')
.\管理端\USB-SSH-Connect.exe check abcdef01
.\管理端\USB-SSH-Connect.exe task abcdef01 '检查 SSH 状态'
.\管理端\USB-SSH-Connect.exe task-status abcdef01 0123456789abcdef0123456789abcdef
```

- **带口令的 SSH 私钥**。使用现场终端显示的 OpenSSH 命令。连接器目前需要能直接读取的私钥。
- **Pi 和 GLM**。将 `程序/glm-access.example.json` 复制为 `程序/glm-access.json`，在本地填写 GLM API 密钥。
- **留言板**。可用 `USB-SSH-Board.exe init <新目录> <http://公网地址> <完整设备名>` 为每台现场电脑生成配对。将生成的 `field.json` 放在现场的 `程序/public-board.json`，由中转端使用 `board.json` 启动留言板，管理端保留 `manager.json`。公网留言适合公开文字。
- **管理员访问**。需要时在现场启动 `程序/USB-SSH-Admin.exe`，由现场人员确认 Windows UAC。管理员会话保持到现场人员手动退出。

## 构建

在 Windows x64 使用 PowerShell 7 和 `go.mod` 指定的 Go 工具链。

```powershell
go test ./... -count=1 -timeout 120s
go vet ./...
.\build.ps1
```

输出为 `dist/USB-SSH-Windows-x64.zip`。默认生成 SSH 包。需要把 Pi 运行环境一起打包时，向 `build.ps1` 传入 `-NodeExecutable`、`-PiDirectory`、`-NodeLicense` 和 `-PiLicense`。GitHub 的 Windows 下载包内含这个运行环境。发布配置示例中的密钥字段均为空。

Codex 技能位于 [skills/usb-ssh](skills/usb-ssh)。安装后可说 `$usb-ssh 检查设备 abcdef01`。将连接器放在本机 `%LOCALAPPDATA%\USB-SSH-Mail-Pi`，或在调用时给出解压后的连接器路径。
