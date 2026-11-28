# USB SSH

用 U 盘启动 Windows SSH。现场终端显示设备码和连接状态，管理端通过 Tailscale 和 SSH 公钥核验后连接。现场 Pi 可接收已授权的维护任务。

## 使用

1. 解压 Windows x64 发布包。管理电脑登录 Tailscale，在本机生成 SSH 密钥。把公钥复制为 U 盘里的 `程序/controller.pub`。私钥留在管理电脑。
2. 现场双击 `启动SSH.exe`。首次入网可以按终端提示完成授权，或提前在 `程序/tailscale-auth.key` 填入给这台电脑的入网密钥。需要审批的设备由管理员批准。
3. 管理端打开 `管理端/USB-SSH-Connect.exe`，新电脑使用现场终端显示的设备码。现场主终端按 `P` 后回车重开 Pi，按 `Q` 后回车结束现场访问。

```powershell
New-Item -ItemType Directory -Force (Join-Path $env:USERPROFILE '.ssh')
ssh-keygen -t ed25519 -f (Join-Path $env:USERPROFILE '.ssh/id_usb_ssh')
.\管理端\USB-SSH-Connect.exe check abcdef01
.\管理端\USB-SSH-Connect.exe abcdef01
.\管理端\USB-SSH-Connect.exe task abcdef01 '检查 SSH 状态'
.\管理端\USB-SSH-Connect.exe task-status abcdef01 0123456789abcdef0123456789abcdef
```

- **带口令的 SSH 私钥**。使用现场终端显示的 OpenSSH 命令。连接器目前需要能直接读取的私钥。
- **Pi 和 GLM**。将 `程序/glm-access.example.json` 复制为 `程序/glm-access.json`，在本地填写 GLM API 密钥。管理端回执可查询是否排队或接收，执行结果显示在现场 Pi 窗口。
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
