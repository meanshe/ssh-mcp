//go:build !windows

package cli

import (
	"fmt"
	"os"
	"syscall"
)

// terminateProcess 向进程发送 SIGTERM，请求优雅退出。
//
// 服务端捕获 SIGTERM 后会取消 context：停止接受新请求、
// 关闭所有 SSH 会话、回收 reaper，然后进程自行退出。
func terminateProcess(pid int) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("查找进程 %d 失败: %w", pid, err)
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("向进程 %d 发送 SIGTERM 失败: %w", pid, err)
	}
	return nil
}

// processAlive 判断进程是否仍在运行。
//
// Unix 上可以发信号 0 做存在性探测，不实际投递信号。
func processAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// 信号 0 只做权限与存在性检查，不投递信号。
	return proc.Signal(syscall.Signal(0)) == nil
}
