using System;
using System.Collections.Generic;
using System.Drawing;
using System.IO;
using System.Net;
using System.Text;
using System.Threading.Tasks;
using System.Web.Script.Serialization;
using System.Windows.Forms;

internal sealed class FieldWindow : Form
{
    private readonly Uri origin;
    private readonly string token;
    private readonly Label phase;
    private readonly Label detail;
    private readonly Label agent;
    private readonly TextBox url;
    private readonly TextBox command;
    private readonly TextBox fingerprint;
    private readonly TextBox prompt;
    private readonly RichTextBox history;
    private readonly Button send;
    private readonly Timer timer;
    private bool polling;
    private bool sending;

    [STAThread]
    private static void Main(string[] args)
    {
        Uri origin;
        if (args.Length != 2 || !Uri.TryCreate(args[0], UriKind.Absolute, out origin)
            || origin.Scheme != "http" || origin.Host != "127.0.0.1" || origin.IsDefaultPort || args[1].Length < 20)
            return;
        Application.EnableVisualStyles();
        Application.SetCompatibleTextRenderingDefault(false);
        Application.Run(new FieldWindow(origin, args[1]));
    }

    private FieldWindow(Uri origin, string token)
    {
        this.origin = origin;
        this.token = token;
        Text = "USB SSH 助手";
        StartPosition = FormStartPosition.CenterScreen;
        Size = new Size(860, 700);
        MinimumSize = new Size(690, 560);
        AutoScaleMode = AutoScaleMode.Dpi;
        Font = new Font("Microsoft YaHei UI", 9F);
        BackColor = Color.FromArgb(240, 245, 251);

        TableLayoutPanel page = Grid(1, 3);
        page.Padding = new Padding(22, 16, 22, 18);
        page.RowStyles.Add(new RowStyle(SizeType.Absolute, 56));
        page.RowStyles.Add(new RowStyle(SizeType.Absolute, 212));
        page.RowStyles.Add(new RowStyle(SizeType.Percent, 100));
        Controls.Add(page);
        Label title = LabelOf("USB SSH 助手", 20, Color.FromArgb(28, 46, 75));
        page.Controls.Add(title, 0, 0);

        TableLayoutPanel connection = Grid(3, 5);
        connection.BackColor = Color.White;
        connection.Padding = new Padding(14, 8, 14, 10);
        connection.Margin = new Padding(0, 0, 0, 12);
        connection.ColumnStyles.Add(new ColumnStyle(SizeType.Absolute, 106));
        connection.ColumnStyles.Add(new ColumnStyle(SizeType.Percent, 100));
        connection.ColumnStyles.Add(new ColumnStyle(SizeType.Absolute, 66));
        foreach (int height in new int[] { 28, 28, 29, 52, 28 }) connection.RowStyles.Add(new RowStyle(SizeType.Absolute, height));
        phase = LabelOf("正在连接", 11, Color.FromArgb(38, 96, 164));
        detail = LabelOf("正在启动 Tailscale 私网。", 9, Color.FromArgb(63, 82, 104));
        connection.Controls.Add(phase, 0, 0);
        connection.SetColumnSpan(phase, 3);
        connection.Controls.Add(detail, 0, 1);
        connection.SetColumnSpan(detail, 3);
        url = AddConnectionField(connection, 2, "授权地址", false);
        command = AddConnectionField(connection, 3, "SSH 命令", true);
        fingerprint = AddConnectionField(connection, 4, "主机指纹", false);
        page.Controls.Add(connection, 0, 1);

        TableLayoutPanel chat = Grid(1, 3);
        chat.Padding = new Padding(14, 8, 14, 14);
        chat.BackColor = Color.White;
        chat.RowStyles.Add(new RowStyle(SizeType.Absolute, 36));
        chat.RowStyles.Add(new RowStyle(SizeType.Percent, 100));
        chat.RowStyles.Add(new RowStyle(SizeType.Absolute, 48));
        page.Controls.Add(chat, 0, 2);
        TableLayoutPanel heading = Grid(2, 1);
        heading.ColumnStyles.Add(new ColumnStyle(SizeType.Percent, 100));
        heading.ColumnStyles.Add(new ColumnStyle(SizeType.Absolute, 135));
        heading.Controls.Add(LabelOf("Pi Agent · GLM", 11F, Color.FromArgb(28, 46, 75)), 0, 0);
        agent = LabelOf("正在加载配置", 9, Color.FromArgb(38, 96, 164));
        agent.TextAlign = ContentAlignment.MiddleRight;
        heading.Controls.Add(agent, 1, 0);
        chat.Controls.Add(heading, 0, 0);
        history = new RichTextBox { Dock = DockStyle.Fill, BorderStyle = BorderStyle.FixedSingle, ReadOnly = true,
            BackColor = Color.FromArgb(248, 250, 254), DetectUrls = false, Font = Font, AccessibleName = "对话记录" };
        chat.Controls.Add(history, 0, 1);
        TableLayoutPanel composer = Grid(2, 1);
        composer.Padding = new Padding(0, 9, 0, 0);
        composer.ColumnStyles.Add(new ColumnStyle(SizeType.Percent, 100));
        composer.ColumnStyles.Add(new ColumnStyle(SizeType.Absolute, 76));
        prompt = new TextBox { Dock = DockStyle.Fill, Name = "PiPrompt", AccessibleName = "Pi 对话输入", MaxLength = 2000 };
        prompt.KeyDown += async delegate(object sender, KeyEventArgs e) {
            if (e.KeyCode != Keys.Enter) return;
            e.SuppressKeyPress = true;
            await SendMessage();
        };
        send = new Button { Dock = DockStyle.Fill, Text = "发送", Name = "PiSend", AccessibleName = "发送", FlatStyle = FlatStyle.Flat,
            BackColor = Color.FromArgb(34, 91, 161), ForeColor = Color.White };
        send.FlatAppearance.BorderSize = 0;
        send.Click += async delegate { await SendMessage(); };
        composer.Controls.Add(prompt, 0, 0);
        composer.Controls.Add(send, 1, 0);
        chat.Controls.Add(composer, 0, 2);

        timer = new Timer { Interval = 1000 };
        timer.Tick += async delegate { await PollStatus(); };
        Shown += async delegate { timer.Start(); await PollStatus(); };
        FormClosed += delegate { timer.Dispose(); };
    }

    private static TableLayoutPanel Grid(int columns, int rows)
    {
        return new TableLayoutPanel { ColumnCount = columns, RowCount = rows, Dock = DockStyle.Fill, Margin = new Padding(0) };
    }

    private Label LabelOf(string text, float size, Color color)
    {
        return new Label { Text = text, Dock = DockStyle.Fill, TextAlign = ContentAlignment.MiddleLeft,
            ForeColor = color, Font = new Font(Font.FontFamily, size, size > 9 ? FontStyle.Bold : FontStyle.Regular) };
    }

    private TextBox AddConnectionField(TableLayoutPanel parent, int row, string label, bool multiline)
    {
        parent.Controls.Add(LabelOf(label, 9, Color.FromArgb(56, 74, 98)), 0, row);
        TextBox value = new TextBox { Dock = DockStyle.Fill, ReadOnly = true, Multiline = multiline,
            AccessibleName = label, BackColor = Color.FromArgb(246, 249, 253), BorderStyle = BorderStyle.FixedSingle };
        Button copy = new Button { Text = "复制", Dock = DockStyle.Fill, AccessibleName = "复制" + label, FlatStyle = FlatStyle.Flat };
        copy.FlatAppearance.BorderColor = Color.FromArgb(210, 221, 236);
        copy.Click += delegate { if (value.TextLength > 0) { try { Clipboard.SetText(value.Text); } catch (System.Runtime.InteropServices.ExternalException) {} } };
        parent.Controls.Add(value, 1, row);
        parent.Controls.Add(copy, 2, row);
        return value;
    }

    private async Task PollStatus()
    {
        if (polling || IsDisposed) return;
        polling = true;
        try
        {
            Dictionary<string, object> status = await Task.Run(() => Request("status", null, 3000));
            if (IsDisposed) return;
            phase.Text = Read(status, "phase");
            detail.Text = Read(status, "detail");
            agent.Text = Read(status, "agent_status");
            UpdateText(url, Read(status, "enroll_url"));
            UpdateText(command, Read(status, "ssh_command"));
            UpdateText(fingerprint, Read(status, "fingerprint"));
        }
        catch (Exception)
        {
            if (!IsDisposed) phase.Text = "正在尝试恢复连接";
        }
        finally { polling = false; }
    }

    private async Task SendMessage()
    {
        string message = prompt.Text.Trim();
        if (sending || message.Length == 0) return;
        sending = true;
        send.Enabled = false;
        send.Text = "发送中";
        prompt.Clear();
        AppendHistory("你", message);
        try
        {
            Dictionary<string, object> result = await Task.Run(() => Request("chat", message, 90000));
            if (IsDisposed) return;
            string error = Read(result, "error");
            AppendHistory("Pi", String.IsNullOrEmpty(error) ? Read(result, "reply") : error);
        }
        catch (Exception)
        {
            if (!IsDisposed) AppendHistory("Pi", "暂时无法取得回答，请确认网络后重试。");
        }
        finally
        {
            sending = false;
            if (!IsDisposed) { send.Enabled = true; send.Text = "发送"; prompt.Focus(); }
        }
    }

    private void AppendHistory(string role, string text)
    {
        if (history.TextLength > 0) history.AppendText(Environment.NewLine);
        history.AppendText(role + Environment.NewLine + text + Environment.NewLine);
        history.SelectionStart = history.TextLength;
        history.ScrollToCaret();
    }

    private Dictionary<string, object> Request(string path, string message, int timeout)
    {
        HttpWebRequest request = (HttpWebRequest) WebRequest.Create(new Uri(origin, path));
        request.Proxy = null;
        request.AllowAutoRedirect = false;
        request.Timeout = timeout;
        request.ReadWriteTimeout = timeout;
        request.Headers[HttpRequestHeader.Authorization] = "Bearer " + token;
        JavaScriptSerializer json = new JavaScriptSerializer();
        if (message != null)
        {
            request.Method = "POST";
            request.ContentType = "application/json; charset=utf-8";
            byte[] bytes = Encoding.UTF8.GetBytes(json.Serialize(new { message = message }));
            request.ContentLength = bytes.Length;
            using (Stream stream = request.GetRequestStream()) stream.Write(bytes, 0, bytes.Length);
        }
        using (WebResponse response = request.GetResponse())
        using (StreamReader stream = new StreamReader(response.GetResponseStream(), Encoding.UTF8))
            return json.Deserialize<Dictionary<string, object>>(stream.ReadToEnd());
    }

    private static string Read(Dictionary<string, object> data, string name)
    {
        object value;
        return data != null && data.TryGetValue(name, out value) ? value as string ?? "" : "";
    }

    private static void UpdateText(TextBox box, string value)
    {
        if (box.Text != value) box.Text = value;
    }
}
