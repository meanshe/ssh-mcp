// Package main 是 ssh-mcp 的进程入口：只做装配，不含任何协议逻辑。
//
// 命令行由 internal/cli 的 cobra 命令树定义：
//
//	ssh-mcp version          查看版本号
//	ssh-mcp token            生成 MCP 访问 token
//	ssh-mcp serve            启动 MCP 服务（常驻进程）
//	ssh-mcp serve --http     切换为 Streamable HTTP 传输，带 token 鉴权
package main

import (
	"os"

	"github.com/meanshe/ssh-mcp/internal/cli"
	"github.com/meanshe/ssh-mcp/internal/version"
)

// 编译期注入的版本信息；未注入时由 internal/version 回落到默认值。
// 由 Makefile 的 -ldflags "-X github.com/meanshe/ssh-mcp/internal/version.Version=..." 写入。
var (
	buildVersion   = ""
	buildCommit    = ""
	buildTimestamp = ""
)

func main() {
	// panic 兜底：任何未捕获 panic 都必须写 stderr（stdio 传输下 stdout
	// 是协议帧，绝不能写），并保证 SSH 连接与 goroutine 被清理。
	defer cli.RecoverPanic()

	// 注入编译期版本信息。
	if buildVersion != "" {
		version.Version = buildVersion
	}
	if buildCommit != "" {
		version.Commit = buildCommit
	}
	if buildTimestamp != "" {
		version.BuildTime = buildTimestamp
	}

	os.Exit(cli.Execute())
}
