package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

// newStopCommand 构造 stop 子命令。
//
// 用于停掉 `serve --http --daemon` 拉起的后台常驻进程。
func newStopCommand(gf *globalFlags) *cobra.Command {
	var (
		pidFile string
		wait    time.Duration
	)

	cmd := &cobra.Command{
		Use:   "stop",
		Short: "停止后台常驻的 ssh-mcp 进程",
		Long: `停止由 "ssh-mcp serve --http --daemon" 启动的后台进程。

进程会收到终止信号，随后优雅关闭：停止接受新请求、
关闭所有 SSH 会话、回收 reaper。

  ssh-mcp stop --pid-file /var/run/ssh-mcp.pid`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if pidFile == "" {
				return fmt.Errorf("必须指定 --pid-file")
			}
			pid, alreadyStopped, err := stopDaemon(pidFile)
			if err != nil {
				return err
			}
			if alreadyStopped {
				// 进程本来就没在跑（残留或缺失 pid 文件），幂等返回成功。
				if pid == 0 {
					cmd.Printf("pid 文件 %s 不存在，没有正在运行的进程\n", pidFile)
					return nil
				}
				cmd.Printf("进程 %d 已不在运行，已清理 pid 文件 %s\n", pid, pidFile)
				return nil
			}
			if wait <= 0 {
				cmd.Printf("已发送停止信号（pid %d，pid 文件 %s）\n", pid, pidFile)
				return nil
			}
			// 等进程真正退出，避免调用方紧接着重启时端口还没释放。
			if err := waitProcessExit(pid, wait); err != nil {
				return err
			}
			// 进程退出后清理 pid 文件。
			// daemon 自己也会在退出时删这个文件，但进程被强杀（SIGKILL / taskkill /F）
			// 时 defer 不会执行，pid 文件会残留 —— 这里兜底清理。
			removePIDFile(pidFile)
			cmd.Printf("进程 %d 已退出（pid 文件 %s）\n", pid, pidFile)
			return nil
		},
	}

	cmd.Flags().StringVar(&pidFile, "pid-file", "", "pid 文件路径（必填）")
	cmd.Flags().DurationVar(&wait, "wait", 0,
		"等待进程真正退出的最长时间（如 10s）；0 表示只发信号不等")
	return cmd
}

// waitProcessExit 轮询等待进程退出。
func waitProcessExit(pid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("进程 %d 在 %s 内未退出", pid, timeout)
}
