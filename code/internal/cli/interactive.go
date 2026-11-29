package cli

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// isInteractiveConsole 判断当前进程是否由人在控制台直接启动（双击 exe / 终端敲命令）。
//
// 判据：stdin 和 stdout 同时是字符设备（os.ModeCharDevice）。
//   - 双击 exe：Windows 为进程分配 conhost，stdin/stdout 都是字符设备 → true。
//   - MCP 客户端拉起：两端都是匿名管道 → false，继续走 stdio。
//   - 输出重定向到文件：stdout 是普通文件 → false，走 stdio，避免污染重定向内容。
//
// 只认字符设备而非「非管道」是为了避开 /dev/null 这类特殊文件被误判为交互。
func isInteractiveConsole() bool {
	return bothCharDevice(os.Stdin, os.Stdout)
}

// bothCharDevice 是可注入的判定核心，便于用管道/普通文件做单元测试。
func bothCharDevice(in, out *os.File) bool {
	return isCharDevice(in) && isCharDevice(out)
}

// isCharDevice 判断文件句柄是否为字符设备（控制台 / tty）。
func isCharDevice(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// runDoubleClick 处理「人双击启动」场景：以 HTTP 常驻，并把接入信息打印到屏幕。
//
// 与 serve --http 的差别只在于启动便利性和信息展示，服务本体共用 runServe。
// stdout 此时是控制台而非协议通道，因此可以直接打印接入信息；
// 服务端日志仍走 stderr，两者不冲突。
func runDoubleClick(cmd *cobra.Command, gf globalFlags) error {
	opts := serveOptions{
		http:       true,
		addr:       "127.0.0.1:8080",
		configPath: gf.configFile,
	}

	// 提前生成 token，用于把可复制的接入配置一起打印出来。
	// runHTTP 内部再次 EnsureToken 时命中同一文件，不会二次生成。
	tokenPath := resolveTokenPath(opts.tokenPath, opts.configPath)
	token, err := EnsureToken(tokenPath)
	if err != nil {
		return fmt.Errorf("准备访问 token 失败: %w", err)
	}

	printLaunchInfo(cmd, opts.addr, tokenPath, token)

	// HTTP 服务常驻阻塞；Ctrl+C 由 signalContext 优雅收尾。
	err = runServe(cmd, gf, opts)
	if err != nil {
		// 双击场景下进程退出时控制台会立刻关闭，错误一闪而过。
		// 停顿等一次回车，让人看清失败原因。管道/重定向场景不进这个分支。
		fmt.Fprintln(cmd.OutOrStdout(), "\n启动失败，按回车键退出...")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	return err
}

// printLaunchInfo 在控制台打印 HTTP 接入信息。
//
// 输出格式刻意贴近 .mcp.json.http.example，用户可直接复制粘贴。
func printLaunchInfo(cmd *cobra.Command, addr, tokenPath, token string) {
	w := cmd.OutOrStdout()
	url := "http://" + addr

	fmt.Fprintln(w, "ssh-mcp HTTP 服务已启动（双击启动模式）")
	fmt.Fprintln(w, strings.Repeat("=", 60))
	fmt.Fprintf(w, "  接入地址 : %s\n", url)
	fmt.Fprintf(w, "  Token    : %s\n", token)
	fmt.Fprintf(w, "  Token 文件: %s\n", tokenPath)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  在 MCP 客户端配置中粘贴以下内容：")
	fmt.Fprintln(w, "  {")
	fmt.Fprintln(w, `    "mcpServers": {`)
	fmt.Fprintln(w, `      "ssh": {`)
	fmt.Fprintln(w, `        "type": "http",`)
	fmt.Fprintf(w, "        \"url\": \"%s\",\n", url)
	fmt.Fprintf(w, "        \"headers\": { \"Authorization\": \"Bearer %s\" }\n", token)
	fmt.Fprintln(w, "      }")
	fmt.Fprintln(w, "    }")
	fmt.Fprintln(w, "  }")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  按 Ctrl+C 停止服务。关闭此窗口也会停止服务。")
	fmt.Fprintln(w, strings.Repeat("=", 60))
}
