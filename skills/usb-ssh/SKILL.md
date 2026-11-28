---
name: usb-ssh
description: 使用现有 USB SSH 现场包和管理端连接器定位获准入网的 Windows 电脑，核验 SSH 身份并执行用户授权的维护任务。用于现场设备码、U 盘远程维护和现场 Pi 任务。
---

# USB SSH 现场连接

管理端在本机 Windows 执行。现场人员双击新版现场包的 `启动SSH.exe`。终端显示 8 位设备码，首次授权或设备审批由相应人员完成。

```powershell
$usbPackageDir = Join-Path $env:LOCALAPPDATA 'USB-SSH-Mail-Pi'
$usbConnect = Join-Path $usbPackageDir 'USB-SSH-Connect.exe'
& $usbConnect check
```

若默认路径不存在，使用解压目录 `管理端/USB-SSH-Connect.exe`，或用户给出的连接器路径。

## 定位和核验

- 用户给出设备码时运行 `& $usbConnect check $usbDeviceCode`。接受 8 位十六进制短码或 `list` 中的完整设备名。
- 单纯确认能否连接且未指定设备时用 `check`。它只在唯一在线设备时连接。多台时运行 `& $usbConnect list`，用现场终端的 8 位设备码选定目标。短码冲突时，请现场提供就绪终端登录命令里 `HostKeyAlias=` 后面的完整设备名，用该名称运行 `check` 或 `task`。完整名称仍有冲突时停止。
- 连接器通过本机 Tailscale 定位设备，在一次 SSH 握手中核对主机密钥并保存完整公钥。信任连接器的验证结果；主机密钥不匹配时停止，报告设备名及错误。

## 执行和回报

用户已明确目标和动作时，直接执行对应命令，一次握手即可。下面的主机名查询可用来确认 SSH 会话关联的实际机器。

```powershell
'hostname', 'exit' | & $usbConnect $usbDeviceCode
$usbTask = '用 ssh_status 检查连接状态，并在现场终端报告结果。'
& $usbConnect task $usbDeviceCode $usbTask
# 用提交时显示的编号查回执。
& $usbConnect task-status $usbDeviceCode $usbTaskId
```

- 按用户授权执行该台电脑的常规维护。需要现场交互时，双击连接器可直连唯一设备，也可从终端按设备码连接。需在现场桌面打开已核对的 B 站 BV 视频时，用完整版现场 Pi 已有的视频工具。
- `task` 进入现场 Pi 队列。SSH 握手后，管理端最多等待 8 秒。新版 `task-status` 按编号查询是否排队或接收；提交超时先查原编号。执行结果看现场工具回执。Pi 退出时，现场主终端按 `P` 后回车即可重开，SSH 会话继续。
- 公网留言只作文字转述。新版留言板绑定现场设备，另一台电脑需要独立配对。凭据和授权链接留在本机或由现场人员私下交接。
- 管理员会话由现场人员确认 Windows UAC 后开启，保持到现场人员手动退出。

## 一步排查

现场等待审批时请管理员批准；现场等待授权时请现场人员在终端完成授权；找不到设备时核对现场窗口是否显示就绪、管理端 Tailscale 是否在线。仅在暂时性连接失败时重试一次。现场包使用项目发布的 `USB-SSH-Windows-x64.zip`。回报设备码、实测状态和必要的下一步。
