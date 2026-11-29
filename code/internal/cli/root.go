package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/spf13/cobra"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/logx"
	mcpframework "github.com/meanshe/ssh-mcp/internal/mcp"
	"github.com/meanshe/ssh-mcp/internal/session"
	"github.com/meanshe/ssh-mcp/internal/sshconfig"
	"github.com/meanshe/ssh-mcp/internal/sshx"
	"github.com/meanshe/ssh-mcp/internal/tools"
)

// globalFlags 是所有子命令共享的全局参数。
type globalFlags struct {
	// configFile 指定配置文件路径；空则按 config.Load 的候选顺序查找。
	configFile string
	// logLevel 覆盖配置里的日志级别。
	logLevel string
}

// Execute 是 CLI 入口。返回进程退出码。
func Execute() int {
	root := NewRootCommand()
	if err := root.Execute(); err != nil {
		// cobra 已经把错误信息打到 stderr 了，这里只补退出码。
		return 1
	}
	return 0
}

// NewRootCommand 构造根命令。
//
// 根命令本身不做任何事（没有 Run），必须显式指定子命令。
// 历史上 `ssh-mcp` 是直接跑 stdio 服务端的，为兼容这种用法，
// 不带子命令时默认执行 serve。
func NewRootCommand() *cobra.Command {
	var gf globalFlags

	root := &cobra.Command{
		Use:   "ssh-mcp",
		Short: "SSH 会话管理 MCP Server",
		Long: `ssh-mcp 是一个 SSH 远程开发 MCP Server，提供 17 个工具：
会话生命周期 ssh_start / ssh_exec / ssh_close / ssh_list / ssh_hosts / ssh_install；
远程开发 ssh_kill / ssh_ls / ssh_cat / ssh_write / ssh_grep / ssh_glob /
ssh_mkdir / ssh_delete / ssh_move / ssh_sync / ssh_push。

典型用法：

  ssh-mcp                  # 终端双击：自动以 HTTP 常驻并显示接入配置
  ssh-mcp serve            # 以 stdio 传输运行，供 MCP 客户端拉起
  ssh-mcp serve --http     # 以 Streamable HTTP 传输常驻运行，用 token 鉴权
  ssh-mcp version          # 查看版本号
  ssh-mcp token            # 生成 MCP 访问 token

不带参数时：stdin/stdout 都是控制台（双击 exe）则以 HTTP 常驻；
由 MCP 客户端用管道拉起则走 stdio，保持协议通道纯净。`,
		SilenceUsage:  true,
		SilenceErrors: false,
		// 不带子命令时按启动方式分流：双击走 HTTP，管道拉起走 stdio。
		RunE: func(cmd *cobra.Command, args []string) error {
			if isInteractiveConsole() {
				return runDoubleClick(cmd, gf)
			}
			return runServe(cmd, gf, serveOptions{})
		},
	}

	// cobra 的 Print 系列默认写 stderr（为了不污染管道），
	// 但 version / token 的输出是要给脚本捕获的显式结果，改为 stdout。
	// 注意：这不影响 stdio 传输模式 —— 那种模式下走的是
	// SDK 的 StdioTransport，直接写 os.Stdout，不经过 cobra。
	root.SetOut(os.Stdout)

	root.PersistentFlags().StringVar(&gf.configFile, "config", "",
		"配置文件路径（默认依次尝试 ./config/config.env、./config.env、~/.config/ssh-mcp/config.env）")
	root.PersistentFlags().StringVar(&gf.logLevel, "log-level", "",
		"日志级别：debug / info / warn / error（覆盖配置文件）")

	root.AddCommand(newVersionCommand())
	root.AddCommand(newTokenCommand(&gf))
	root.AddCommand(newServeCommand(&gf))
	root.AddCommand(newStopCommand(&gf))

	return root
}

// newVersionCommand 构造 version 子命令。
func newVersionCommand() *cobra.Command {
	var short bool

	cmd := &cobra.Command{
		Use:   "version",
		Short: "查看版本号",
		Long: `查看 ssh-mcp 的版本号、构建 commit、构建时间与目标平台。

构建信息通过 -ldflags 在编译期注入；未注入的字段显示为 dev / unknown。`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			info := Current()
			if short {
				cmd.Println(info.Version)
				return nil
			}
			cmd.Printf("ssh-mcp %s\n", info.Version)
			cmd.Printf("  commit:     %s\n", info.Commit)
			cmd.Printf("  build_time: %s\n", info.BuildTime)
			cmd.Printf("  go:         %s\n", info.GoVersion)
			cmd.Printf("  platform:   %s\n", info.Platform)
			return nil
		},
	}

	cmd.Flags().BoolVar(&short, "short", false, "只输出版本号，便于脚本捕获")
	return cmd
}

// assemble 负责把配置、known_hosts、ssh config 与 MCP Server 组装起来。
//
// serve 与其它需要连真机的子命令共用这条装配路径。
func assemble(gf globalFlags) (*tools.Runtime, *sdk.Server, func(), error) {
	cfg, err := config.Load(gf.configFile)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("加载配置失败: %w", err)
	}
	if gf.logLevel != "" {
		cfg.LogLevel = gf.logLevel
	}

	logx.Init(cfg.LogLevel) // stderr only

	kh, err := sshx.NewKnownHostStore(cfg.KnownHostsFile, cfg.StrictHostKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("初始化 known_hosts 失败: %w", err)
	}

	// 解析 ~/.ssh/config：用于把主机别名（如 dev）解析成实际地址、用户与端口。
	// 解析失败不致命 —— 没有 config 文件是正常状态，此时 host 按字面量处理。
	sshCfg, cfgErr := sshconfig.Load(cfg.SSHConfigFile)
	if cfgErr != nil {
		logx.Error("ssh_config", cfgErr)
	}

	rt := &tools.Runtime{
		Config:     cfg,
		Store:      session.NewStore(cfg, kh),
		KnownHosts: kh,
		SSHConfig:  sshCfg,
	}
	srv, err := mcpframework.New(rt) // 注册 17 个工具
	if err != nil {
		return nil, nil, nil, fmt.Errorf("创建 MCP Server 失败: %w", err)
	}

	cleanup := func() {
		rt.Store.Shutdown(context.Background())
	}
	return rt, srv, cleanup, nil
}

// signalContext 返回一个在 SIGINT / SIGTERM 时取消的 context。
//
// 常驻进程必须能在收到信号后优雅退出：先停止接受新请求，
// 再关闭所有 SSH 会话，最后回收 reaper。
func signalContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		cancel()
	}()
	return ctx, cancel
}

// RecoverPanic 是全局 panic 兜底。
//
// 任何未捕获 panic 都必须写 stderr（stdio 传输下 stdout 是协议帧，
// 绝不能写），并保证 SSH 连接与 goroutine 被清理。
func RecoverPanic() {
	if r := recover(); r != nil {
		logx.Error("panic", fmt.Errorf("%v", r), "stack", string(debug.Stack()))
		os.Exit(1)
	}
}
