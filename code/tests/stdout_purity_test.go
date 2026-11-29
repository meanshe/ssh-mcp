package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------------------------------------------------------------------------
// stdout 纯净性回归
// ---------------------------------------------------------------------------

// TestStdoutPurityOverRealProcess 守护一条硬约束：服务端的 stdout 全程
// 只能出现 JSON-RPC 协议帧。stdout 一旦被日志、调试打印或 panic 回溯污染，
// 客户端就会解析失败，而这类问题在功能测试里几乎看不出来。
//
// 实现要点：不使用 sdk.CommandTransport（它内部会自己 StdoutPipe，
// 与外部预设 cmd.Stdout 冲突，报 "exec: Stdout already set"）。
// 这里手工建管道做旁路 tap ——
//
//	srv.stdout ──► pw ──► pr ──► tap goroutine ──┬──► tapW ──► tapR ──► SDK 客户端
//	                                              └──► raw 缓冲区（逐行校验留档）
//
// 这样同一份原始字节既喂给官方 MCP 客户端（证明流本身可解析），
// 又留档做逐行 JSON 校验（能抓到 SDK 已消费完之后的尾部杂散输出）。
//
// 观察时长可加长：
//
//	SSH_MCP_STDOUT_SOAK=5m go test ./tests/ -run TestStdoutPurity -v
func TestStdoutPurityOverRealProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("需要编译并启动真实子进程")
	}

	duration := 20 * time.Second
	if v := strings.TrimSpace(os.Getenv("SSH_MCP_STDOUT_SOAK")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("SSH_MCP_STDOUT_SOAK 解析失败: %v", err)
		}
		duration = d
	}
	t.Logf("stdout 纯净性观察时长: %s", duration)

	bin := buildServerBinary(t)

	// --- 服务端 stdout: 子进程写端 pw，父进程读端 pr ---
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建 stdout 管道失败: %v", err)
	}
	// --- 服务端 stdin: 子进程读端 inR，父进程写端 inW ---
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建 stdin 管道失败: %v", err)
	}
	// --- tap: tapW 写入，tapR 交给 SDK 客户端读 ---
	tapR, tapW, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建 tap 管道失败: %v", err)
	}

	var stderrBuf bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Stdout = pw
	cmd.Stdin = inR
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		t.Fatalf("启动服务端失败: %v", err)
	}
	// 父进程关闭子进程侧管道端，子进程退出后 tap 才能收到 EOF。
	_ = pw.Close()
	_ = inR.Close()

	// --- 旁路 tap：抓原始 stdout 字节并转发给 SDK 客户端 ---
	var (
		rawMu  sync.Mutex
		rawBuf bytes.Buffer
	)
	tapDone := make(chan struct{})
	go func() {
		defer close(tapDone)
		defer func() { _ = tapW.Close() }()
		chunk := make([]byte, 4096)
		for {
			n, rerr := pr.Read(chunk)
			if n > 0 {
				rawMu.Lock()
				rawBuf.Write(chunk[:n])
				rawMu.Unlock()
				// 转发给客户端；客户端已关闭时写失败属正常，忽略。
				_, _ = tapW.Write(chunk[:n])
			}
			if rerr != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), duration+90*time.Second)
	defer cancel()

	session, err := sdk.NewClient(&sdk.Implementation{
		Name:    "stdout-purity-client",
		Version: "0.0.1",
	}, nil).Connect(ctx, &sdk.IOTransport{Reader: tapR, Writer: inW}, nil)
	if err != nil {
		t.Fatalf("MCP 握手失败: %v", err)
	}

	// 握手后必须能列出 17 个工具。
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}
	if len(list.Tools) != 17 {
		t.Errorf("工具总数应为 17，实际 %d", len(list.Tools))
	}

	// 触发一次错误路径：连接必然失败的端口，覆盖错误处理与日志分支。
	if _, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "ssh_start",
		Arguments: map[string]any{
			"host":              "127.0.0.1",
			"port":              1,
			"connect_timeout_s": 1,
		},
	}); err != nil {
		t.Logf("ssh_start 错误路径返回协议级错误（预期）: %v", err)
	}

	// 观察窗口内周期性调用纯本地工具，让日志与序列化路径持续跑起来。
	deadline := time.Now().Add(duration)
	calls := 0
	for time.Now().Before(deadline) {
		if _, err := session.CallTool(ctx, &sdk.CallToolParams{
			Name:      "ssh_hosts",
			Arguments: map[string]any{},
		}); err != nil {
			t.Fatalf("ssh_hosts 调用失败: %v", err)
		}
		calls++
		time.Sleep(2 * time.Second)
	}
	t.Logf("观察窗口内完成 %d 次工具调用", calls)

	// 关闭会话：SDK 关闭 Writer(inW) → 服务端 stdin EOF → 服务端自行退出。
	if err := session.Close(); err != nil {
		t.Logf("关闭会话返回错误（不影响 stdout 判定）: %v", err)
	}

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	select {
	case werr := <-waitDone:
		if werr != nil {
			t.Errorf("服务端退出码异常: %v", werr)
		}
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("服务端在 stdin 关闭后未退出")
	}

	// 等 tap 读到 EOF，拿到完整 stdout 留档。
	select {
	case <-tapDone:
	case <-time.After(10 * time.Second):
		t.Fatalf("stdout tap 未正常结束")
	}

	rawMu.Lock()
	out := rawBuf.String()
	rawMu.Unlock()

	// --- 逐行校验：非空行必须是以 { 开头的合法 JSON ---
	lines := 0
	frames := 0
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lines++
		if trimmed[0] != '{' {
			t.Errorf("stdout 出现非协议行: %q", trimmed)
			continue
		}
		var probe map[string]any
		if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
			t.Errorf("stdout 行不是合法 JSON: %q (err=%v)", trimmed, err)
			continue
		}
		if _, ok := probe["jsonrpc"]; !ok {
			t.Errorf("stdout 行缺少 jsonrpc 字段: %q", trimmed)
			continue
		}
		frames++
	}
	t.Logf("stdout 抓取 %d 字节 / %d 非空行 / %d 合法 JSON-RPC 帧", len(out), lines, frames)
	if lines == 0 {
		t.Fatalf("stdout 一行都没抓到，tap 采集本身有问题")
	}
	if frames != lines {
		t.Errorf("合法 JSON-RPC 帧数 %d 与非空行数 %d 不一致", frames, lines)
	}

	// stderr 走的是另一条通道，不应混入 stdout；但服务端把协议帧写 stderr
	// 同样是错误，这里只做一次粗筛提示。
	if strings.Contains(stderrBuf.String(), `"jsonrpc"`) {
		t.Errorf("stderr 中出现 JSON-RPC 帧，通道混用")
	}
	t.Logf("stderr 抓取 %d 字节", stderrBuf.Len())
}
