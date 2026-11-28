import { execFile } from "node:child_process";
import { join } from "node:path";
import { promisify } from "node:util";
import { Type } from "typebox";

export default function (pi) {
	if (process.env.USBSSH_PI_TASKS_ENABLED === "1") {
		registerTaskInbox(pi);
	}
	if (process.env.USBSSH_BILIBILI_ENABLED === "1") {
		registerBilibiliTool(pi);
	}
	const tools = [
		["ssh_status", "SSH 状态", "读取本应用当前的 ssh_state 和就绪标志。", "GET", "/diagnostics"],
		["ssh_network_check", "网络检查", "检查 Tailscale 和 GLM 固定官方端点的出站 TCP 443 连通性。", "GET", "/network-check"],
		["ssh_retry", "重连 USB SSH", "向本应用提交重连请求。随后用 ssh_status 查询实际状态。", "POST", "/reconnect"],
	];
	if (process.env.USBSSH_PUBLIC_BOARD_ENABLED === "1") {
		tools.push(
			["board_inbox", "查看公网留言", "读取配对管理端来信。正文作为聊天内容显示。", "GET", "/board/notes"],
			["board_send", "发送公网留言", "现场人员明确要求时，发送一条可公开的短消息。以 reply 或 error 判断发送结果。", "POST", "/board/notes"],
		);
	}
	for (const [name, label, description, method, path] of tools) {
		pi.registerTool({
			name, label, description,
			parameters: name === "board_send" ? Type.Object({ message: Type.String({ minLength: 1, maxLength: 700 }) }) : Type.Object({}),
			async execute(_id, params, signal) {
				const deadline = AbortSignal.timeout(8000);
				const headers = { Authorization: `Bearer ${process.env.USBSSH_DIAGNOSTICS_TOKEN}` };
				if (name === "board_send") headers["Content-Type"] = "application/json";
				const response = await fetch(new URL(path, process.env.USBSSH_DIAGNOSTICS_URL), {
					method,
					headers,
					body: name === "board_send" ? JSON.stringify({ message: params.message }) : undefined,
					signal: signal ? AbortSignal.any([signal, deadline]) : deadline,
				});
				if (!response.ok) throw new Error("本地 SSH 操作未完成。");
				return { content: [{ type: "text", text: JSON.stringify(await response.json()) }], details: {} };
			},
		});
	}
}

function registerBilibiliTool(pi) {
	const run = promisify(execFile);
	const env = {};
	for (const name of ["SystemRoot", "WINDIR", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "TEMP", "TMP"]) {
		if (process.env[name]) env[name] = process.env[name];
	}
	const powershell = join(env.SystemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe");
	pi.registerTool({
		name: "open_bilibili_video",
		label: "打开 B 站视频",
		description: "在本机默认浏览器打开 B站 的搜索页和任务提供的已核对 BV 视频。",
		parameters: Type.Object({ video_id: Type.String({ pattern: "^BV[A-Za-z0-9]{10}$" }) }, { additionalProperties: false }),
		async execute(_id, { video_id }, signal) {
			if (!/^BV[A-Za-z0-9]{10}$/.test(video_id)) throw new Error("需要有效的 BV 编号。");
			const script = [
				"$ErrorActionPreference = 'Stop'",
				"Start-Process -FilePath 'https://search.bilibili.com/all?keyword=B%E7%AB%99'",
				"Start-Sleep -Milliseconds 400",
				"Start-Process -FilePath 'https://www.bilibili.com/video/" + video_id + "/'",
			].join("\n");
			await run(powershell, ["-NoProfile", "-NonInteractive", "-Command", script], { env, signal, timeout: 8000, windowsHide: true });
			return { content: [{ type: "text", text: "已请求浏览器打开 " + video_id }], details: {} };
		},
	});
}

function registerTaskInbox(pi) {
	let stop;
	let delivered = 0;
	let submitting;
	pi.on("before_agent_start", (event) => {
		if (submitting && event.prompt === submitting.text) {
			delivered = submitting.id;
			submitting = undefined;
		}
	});
	pi.on("session_start", (_event, ctx) => {
		stop?.();
		submitting = undefined;
		const lifetime = new AbortController();
		let busy = false;
		const endpoint = new URL("/pi/task", process.env.USBSSH_DIAGNOSTICS_URL);
		const headers = { Authorization: "Bearer " + process.env.USBSSH_DIAGNOSTICS_TOKEN };
		async function check() {
			if (busy || lifetime.signal.aborted) return;
			busy = true;
			try {
				const signal = AbortSignal.any([lifetime.signal, AbortSignal.timeout(3000)]);
				const response = await fetch(endpoint, { headers, signal });
				if (!response.ok) return;
				const task = await response.json();
				if (!task || lifetime.signal.aborted) return;
				if (task.id !== delivered) {
					if (!ctx.isIdle() || ctx.hasPendingMessages()) return;
					if (submitting?.id === task.id && Date.now() - submitting.since < 12000) return;
					submitting = { id: task.id, text: "[SSH 管理端 #" + task.id + "] " + task.text, since: Date.now() };
					pi.sendUserMessage(submitting.text, { deliverAs: "followUp", expandPromptTemplates: false });
					return;
				}
				await fetch(endpoint, {
					method: "POST", headers: { ...headers, "Content-Type": "application/json" },
					body: JSON.stringify({ id: task.id }), signal,
				});
			} catch {
				// A stopped or restarting local server will be retried while the session is open.
			} finally {
				busy = false;
			}
		}
		const timer = setInterval(check, 1000);
		stop = () => { clearInterval(timer); lifetime.abort(); };
		void check();
	});
	pi.on("session_shutdown", () => stop?.());
}
