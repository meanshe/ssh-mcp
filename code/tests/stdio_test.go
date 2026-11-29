package tests

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------------------------------------------------------------------------
// stdio 协议回归：服务端进程必须能完成握手
// ---------------------------------------------------------------------------

// TestStdioServerHandshakeOverRealProcess 用真实子进程 + 真实 stdio 管道验证
// 服务端握手。
//
// 这条用例守护一个真实生产缺陷：srv.Run 之外若另起 goroutine 读 os.Stdin，
// 会与 SDK 的 StdioTransport 抢同一个 stdin fd，把 JSON-RPC 帧吞掉，
// 导致任何 MCP 客户端都卡在 initialize 直到超时。
//
// 守护方式：跑真实的 ssh-mcp 二进制，走真实 stdio 管道，要求
// initialize 在限定时间内返回正确响应。
func TestStdioServerHandshakeOverRealProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("需要编译并启动真实子进程")
	}

	bin := buildServerBinary(t)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// CommandTransport 自己管理 stdin/stdout 管道与进程生命周期。
	transport := &sdk.CommandTransport{Command: exec.Command(bin)}
	session, err := sdk.NewClient(&sdk.Implementation{
		Name:    "stdio-regression-client",
		Version: "0.0.1",
	}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("stdio 握手失败（服务端可能抢读了 stdin 的协议帧）: %v", err)
	}
	defer session.Close()

	// 握手成功后必须能列出工具。
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}
	if len(list.Tools) != 17 {
		t.Errorf("工具总数应为 17，实际 %d", len(list.Tools))
	}
}

// buildServerBinary 把 ssh-mcp 编译成临时二进制，返回其路径。
func buildServerBinary(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	out := filepath.Join(dir, "ssh-mcp")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}

	cmd := exec.Command("go", "build", "-o", out, "../cmd/ssh-mcp")
	cmd.Dir = "."
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("编译 ssh-mcp 失败: %v", err)
	}
	return out
}
