package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/meanshe/ssh-mcp/internal/logx"
	mcpframework "github.com/meanshe/ssh-mcp/internal/mcp"
)

// serveOptions 是 serve 子命令的参数集合。
type serveOptions struct {
	// http 开启 Streamable HTTP 传输；关闭时用 stdio。
	http bool
	// addr 是 HTTP 监听地址，形如 127.0.0.1:8080。
	addr string
	// tokenPath 是 token 文件路径。
	tokenPath string
	// pidFile 写入进程 PID，便于外部管理。
	pidFile string
	// logFile 是后台模式的日志落盘路径。
	logFile string
	// daemon 放到后台运行（父进程立刻返回）。
	daemon bool
	// noAuth 关闭 token 鉴权，仅建议在隔离网络内使用。
	noAuth bool
	// sessionTimeout 是 HTTP 侧 MCP 会话空闲回收时间。
	sessionTimeout time.Duration
	// configPath 是配置文件路径，参与 token 文件路径的优先级解析。
	configPath string
}

// newServeCommand 构造 serve 子命令。
func newServeCommand(gf *globalFlags) *cobra.Command {
	opts := serveOptions{}

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "启动 MCP 服务（常驻进程）",
		Long: `启动 ssh-mcp MCP 服务。

默认以 stdio 传输运行 —— MCP 客户端把它作为子进程拉起，
客户端关闭 stdin 时进程退出。

加 --http 则切换为 Streamable HTTP 传输，进程常驻监听，
供远程 MCP 客户端通过 URL 接入，此时必须带 token 鉴权。

  ssh-mcp serve                       # stdio，由客户端拉起
  ssh-mcp serve --http --addr :8080   # HTTP 常驻
  ssh-mcp serve --http --daemon       # HTTP 常驻并转入后台`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.configPath = gf.configFile
			return runServe(cmd, *gf, opts)
		},
	}

	cmd.Flags().BoolVar(&opts.http, "http", false, "使用 Streamable HTTP 传输（默认 stdio）")
	cmd.Flags().StringVar(&opts.addr, "addr", "127.0.0.1:8080", "HTTP 监听地址")
	cmd.Flags().StringVar(&opts.tokenPath, "token-file", "", "token 文件路径（默认 ~/.config/ssh-mcp/token）")
	cmd.Flags().StringVar(&opts.pidFile, "pid-file", "", "把进程 PID 写入该文件")
	cmd.Flags().StringVar(&opts.logFile, "log-file", "", "后台模式的日志文件（默认与 pid/token 同目录的 ssh-mcp.log）")
	cmd.Flags().BoolVar(&opts.daemon, "daemon", false, "转入后台运行（仅 HTTP 模式支持）")
	cmd.Flags().BoolVar(&opts.noAuth, "no-auth", false, "关闭 token 鉴权（仅限隔离网络）")
	cmd.Flags().DurationVar(&opts.sessionTimeout, "session-timeout", 0,
		"HTTP 侧 MCP 会话空闲回收时间（如 30m）；0 表示不回收")

	return cmd
}

// runServe 是 serve 的实际执行体。
func runServe(cmd *cobra.Command, gf globalFlags, opts serveOptions) error {
	if opts.daemon && !opts.http {
		return errors.New("--daemon 只在 --http 模式下可用：stdio 传输必须由客户端拉起并管理生命周期")
	}

	// 后台模式：重新执行自身，带 --foreground 标记避免无限 fork。
	if opts.daemon {
		return runDaemon(cmd, opts)
	}

	rt, srv, cleanup, err := assemble(gf)
	if err != nil {
		return err
	}
	defer cleanup()

	ctx, cancel := signalContext()
	defer cancel()

	rt.Store.StartReaper(ctx) // time.Ticker，Shutdown 时 Stop

	if opts.pidFile != "" {
		if err := writePIDFile(opts.pidFile); err != nil {
			return err
		}
		defer os.Remove(opts.pidFile)
	}

	if !opts.http {
		// 注意：不要在这里另起 goroutine 读 os.Stdin。
		// MCP SDK 的 StdioTransport 已经独占 os.Stdin 来读 JSON-RPC 帧，
		// 第二个读者会抢走协议帧，导致握手永远收不到响应。
		// 客户端关闭 stdin 时，SDK 的 ioConn 会读到 io.EOF 并结束会话，
		// srv.Run 返回后 main 自然退出。
		if err := srv.Run(ctx, &mcpframework.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("服务运行失败: %w", err)
		}
		return nil
	}

	return runHTTP(ctx, srv, opts)
}

// runHTTP 启动 Streamable HTTP 服务并常驻阻塞。
func runHTTP(ctx context.Context, srv *sdk.Server, opts serveOptions) error {
	tokenPath := resolveTokenPath(opts.tokenPath, opts.configPath)
	token := ""
	if !opts.noAuth {
		tok, err := EnsureToken(tokenPath)
		if err != nil {
			return fmt.Errorf("准备访问 token 失败: %w", err)
		}
		token = tok
	}

	// SDK 的 StreamableHTTPHandler 负责 MCP 协议本身，
	// 这里在外面套一层 Bearer token 鉴权中间件。
	handler := sdk.NewStreamableHTTPHandler(
		func(r *http.Request) *sdk.Server { return srv },
		&sdk.StreamableHTTPOptions{
			SessionTimeout: opts.sessionTimeout,
		},
	)

	var guarded http.Handler = handler
	if token != "" {
		guarded = tokenAuth(token, handler)
	}

	ln, err := net.Listen("tcp", opts.addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", opts.addr, err)
	}

	httpSrv := &http.Server{
		Handler:           guarded,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// 打印接入信息到 stderr —— stdout 保留给 stdio 模式下的协议帧。
	logx.Info("http_listening", "addr", ln.Addr().String())
	if token != "" {
		logx.Info("token_path", "path", tokenPath)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("HTTP 服务异常退出: %w", err)
		}
		return nil
	case <-ctx.Done():
		// 优雅退出：停止接受新请求，给在途请求一点时间完成。
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutCancel()
		if err := httpSrv.Shutdown(shutCtx); err != nil {
			logx.Error("http_shutdown", err)
		}
		return nil
	}
}

// tokenAuth 返回一个校验 Authorization: Bearer <token> 的中间件。
//
// 校验失败返回 401，并带上 WWW-Authenticate 头。
// 用恒定时间比较，避免时间侧信道。
func tokenAuth(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := ""
		auth := r.Header.Get("Authorization")
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			got = strings.TrimSpace(auth[len("bearer "):])
		} else if q := r.URL.Query().Get("token"); q != "" {
			// 兼容部分客户端只能配 URL 的情况。
			got = q
		}

		if !TokenMatches(got, token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ssh-mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// writePIDFile 把当前进程 PID 写入文件。
func writePIDFile(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建 pid 文件目录 %s 失败: %w", dir, err)
	}
	content := strconv.Itoa(os.Getpid()) + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("写 pid 文件 %s 失败: %w", path, err)
	}
	return nil
}

// runDaemon 把自身重新拉起为后台进程。
//
// 采用「父进程 exec 子进程，父进程等子进程写好 pid 文件后退出」的方式，
// 不依赖平台特有的 fork 行为，跨 Linux / Windows 一致。
func runDaemon(cmd *cobra.Command, opts serveOptions) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取可执行文件路径失败: %w", err)
	}

	args := []string{"serve", "--http", "--addr", opts.addr}
	if opts.tokenPath != "" {
		args = append(args, "--token-file", opts.tokenPath)
	}
	if opts.pidFile != "" {
		args = append(args, "--pid-file", opts.pidFile)
	}
	if opts.logFile != "" {
		args = append(args, "--log-file", opts.logFile)
	}
	if opts.noAuth {
		args = append(args, "--no-auth")
	}
	if opts.sessionTimeout > 0 {
		args = append(args, "--session-timeout", opts.sessionTimeout.String())
	}
	// 透传全局参数。
	if f := cmd.Flags().Lookup("config"); f != nil && f.Value.String() != "" {
		args = append(args, "--config", f.Value.String())
	}
	if f := cmd.Flags().Lookup("log-level"); f != nil && f.Value.String() != "" {
		args = append(args, "--log-level", f.Value.String())
	}

	// 日志落盘：后台进程没有终端，stderr 必须重定向到文件。
	//
	// 注意：日志文件必须与 pid 文件分开。共用同一个文件会把日志行
	// 追加到 pid 后面，stop 命令解析 pid 时就会失败。
	logPath := resolveLogPath(opts)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("打开日志文件 %s 失败: %w", logPath, err)
	}
	defer logFile.Close()

	proc, err := startDetached(exe, args, logFile)
	if err != nil {
		return err
	}
	// 不 Wait：子进程要活到被显式停止。
	// 只释放句柄，让子进程成为孤儿由 init 接管。
	fmt.Fprintf(cmd.OutOrStdout(), "后台进程已启动，pid=%d，日志=%s\n", proc.Process.Pid, logPath)
	return nil
}

// resolveLogPath 决定后台进程的日志文件路径。
//
// 优先级：--log-file > pid 文件同目录下的 ssh-mcp.log >
// token 文件同目录下的 ssh-mcp.log。
func resolveLogPath(opts serveOptions) string {
	if opts.logFile != "" {
		return opts.logFile
	}
	if opts.pidFile != "" {
		return filepath.Join(filepath.Dir(opts.pidFile), "ssh-mcp.log")
	}
	base := resolveTokenPath(opts.tokenPath, opts.configPath)
	if base == "" {
		return "ssh-mcp.log"
	}
	return filepath.Join(filepath.Dir(base), "ssh-mcp.log")
}

// removePIDFile 删除 pid 文件，忽略「文件不存在」错误。
//
// 用于 stop 收尾：进程被强杀时 daemon 自身的 defer 清理不会执行，
// 残留的 pid 文件会让下次 stop 读到已经失效的 pid。
func removePIDFile(path string) {
	if path == "" {
		return
	}
	_ = os.Remove(path)
}

// stopDaemon 按 pid 文件停掉后台进程，返回被终止的 pid。
//
// 供 `ssh-mcp stop` 使用：读 pid、发终止信号。
//
// 进程可能已经退出但 pid 文件残留（崩溃、机器重启、被 OOM 杀掉等），
// 这种情况下不应报错，而是清理陈旧 pid 文件并告知调用方
// 进程本来就没在跑 —— stop 必须幂等，重复执行不应当失败。
func stopDaemon(pidFile string) (pid int, alreadyStopped bool, err error) {
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		if os.IsNotExist(err) {
			// pid 文件不存在：进程启动时没配 pid 文件，或已正常退出并自行清理。
			// 两种情况都表示没有进程需要停，幂等返回成功。
			return 0, true, nil
		}
		return 0, false, fmt.Errorf("读取 pid 文件 %s 失败: %w", pidFile, err)
	}
	// 只取第一行：pid 文件可能被日志内容污染，取首行更健壮。
	first, _, _ := strings.Cut(string(raw), "\n")
	pid, err = strconv.Atoi(strings.TrimSpace(first))
	if err != nil {
		return 0, false, fmt.Errorf("pid 文件 %s 内容不合法: %w", pidFile, err)
	}

	// 先探活：进程已经不在了就不用再发信号，直接清理陈旧 pid 文件。
	if !processAlive(pid) {
		if rmErr := os.Remove(pidFile); rmErr != nil && !os.IsNotExist(rmErr) {
			return pid, true, fmt.Errorf("进程 %d 已不在运行，但清理 pid 文件 %s 失败: %w", pid, pidFile, rmErr)
		}
		return pid, true, nil
	}

	if err := terminateProcess(pid); err != nil {
		return pid, false, err
	}
	return pid, false, nil
}
