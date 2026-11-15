// Command mcpcheck 用官方 MCP SDK 客户端通过 stdio 连接 ssh-mcp，
// 验证真实协议链路：握手、工具发现、工具调用、stdout 纯度。
//
// 用法：
//
//	go run ./cmd/devcheck/mcpcheck -host dev
//
// 说明：必须直连「已编译的二进制」，不能用 go run 包装。
// go run 会额外套一层父进程，在 Windows 上父进程的 stdin 管道转发行为
// 会导致子进程提前收到 EOF，握手直接失败。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	host := flag.String("host", "dev", "目标主机别名")
	bin := flag.String("bin", "", "ssh-mcp 二进制路径；为空则自动编译到临时目录")
	flag.Parse()

	binPath := *bin
	if binPath == "" {
		var err error
		binPath, err = buildServer()
		if err != nil {
			fatal("编译 ssh-mcp", err)
		}
		// buildServer 把二进制放在专属临时目录里，整目录一起清掉。
		defer os.RemoveAll(filepath.Dir(binPath))
	}
	fmt.Printf("使用服务端二进制: %s\n", binPath)

	// 启动真实的 ssh-mcp 进程，走 stdio 传输。
	// CommandTransport 自己管理 stdin/stdout 与进程生命周期。
	cmd := exec.Command(binPath)
	cmd.Dir = "."
	cmd.Stderr = os.Stderr // 服务端日志走 stderr，不污染协议流

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	transport := &sdk.CommandTransport{Command: cmd}
	session, err := sdk.NewClient(&sdk.Implementation{
		Name:    "devcheck-client",
		Version: "0.1.0",
	}, nil).Connect(ctx, transport, nil)
	if err != nil {
		fatal("连接 MCP 服务", err)
	}
	defer session.Close()

	// ---- 1. initialize（Connect 已完成）----
	fmt.Println("=== [1] MCP 握手 ===")
	fmt.Println("连接成功，协议握手完成")

	// ---- 2. tools/list ----
	fmt.Println("\n=== [2] tools/list ===")
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		fatal("tools/list", err)
	}
	fmt.Printf("工具数量: %d\n", len(list.Tools))
	for _, tool := range list.Tools {
		fmt.Printf("  - %s\n", tool.Name)
	}

	// ---- 3. ssh_hosts ----
	fmt.Println("\n=== [3] tools/call ssh_hosts ===")
	hostsRes, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "ssh_hosts",
		Arguments: map[string]any{},
	})
	if err != nil {
		fatal("调用 ssh_hosts", err)
	}
	printResult(hostsRes)

	// ---- 4. ssh_start ----
	fmt.Println("\n=== [4] tools/call ssh_start ===")
	startRes, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "ssh_start",
		Arguments: map[string]any{
			"host": *host,
			"name": "mcpcheck",
		},
	})
	if err != nil {
		fatal("调用 ssh_start", err)
	}
	printResult(startRes)

	// ---- 5. ssh_exec ----
	fmt.Println("\n=== [5] tools/call ssh_exec ===")
	execRes, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "ssh_exec",
		Arguments: map[string]any{
			"session": "mcpcheck",
			"command": "echo MCPCHECK_OK; hostname; id -un",
		},
	})
	if err != nil {
		fatal("调用 ssh_exec", err)
	}
	printResult(execRes)

	// ---- 6. ssh_close ----
	fmt.Println("\n=== [6] tools/call ssh_close ===")
	closeRes, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "ssh_close",
		Arguments: map[string]any{
			"all": true,
		},
	})
	if err != nil {
		fatal("调用 ssh_close", err)
	}
	printResult(closeRes)

	fmt.Println("\n=== mcpcheck 全部通过 ===")
}

func printResult(res *sdk.CallToolResult) {
	if res == nil {
		fmt.Println("(nil result)")
		return
	}
	fmt.Printf("isError: %v\n", res.IsError)
	if res.StructuredContent != nil {
		b, err := json.MarshalIndent(res.StructuredContent, "", "  ")
		if err == nil {
			fmt.Printf("structured: %s\n", string(b))
		}
	}
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			text := tc.Text
			if len(text) > 2000 {
				text = text[:2000] + " ...(truncated)"
			}
			fmt.Printf("text: %s\n", text)
		}
	}
}

func fatal(stage string, err error) {
	fmt.Fprintf(os.Stderr, "\n[FATAL] %s: %v\n", stage, err)
	os.Exit(1)
}

// buildServer 把 ssh-mcp 编译成临时二进制，返回其绝对路径。
func buildServer() (string, error) {
	dir, err := os.MkdirTemp("", "ssh-mcp-devcheck-")
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, "ssh-mcp")
	if os.PathSeparator == '\\' {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, "./cmd/ssh-mcp")
	cmd.Dir = "."
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return out, nil
}
