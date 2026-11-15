//go:build windows

package cli

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// startDetached 启动后台进程并使其脱离当前控制台与作业对象。
//
// Windows 没有 setsid。要让后台进程在父进程退出后继续存活，
// 只用 CREATE_NEW_PROCESS_GROUP 是不够的：进程若被分配在作业对象
// （Job Object）里，父进程所在的作业被关闭时子进程会一起被杀。
//
// 常见于以下场景：
//   - 从 IDE / 终端 / CI runner 启动，父进程本身在作业对象中；
//   - 由服务包装器启动。
//
// CREATE_BREAKAWAY_FROM_JOB 让子进程脱离父进程的作业对象。
// 但它要求父进程所在作业允许 BREAKAWAY_OK，否则 CreateProcess 直接失败
// （ERROR_ACCESS_DENIED）。所以分两步：先带 BREAKAWAY 尝试，
// 失败则退回不带 BREAKAWAY 的普通方式启动，至少保证能跑起来。
func startDetached(exe string, args []string, logFile *os.File) (*exec.Cmd, error) {
	proc := exec.Command(exe, args...)
	proc.Stdout = logFile
	proc.Stderr = logFile
	detachProcess(proc)
	if err := proc.Start(); err == nil {
		return proc, nil
	} else {
		// 降级：不带 CREATE_BREAKAWAY_FROM_JOB 重试。
		retry := exec.Command(exe, args...)
		retry.Stdout = logFile
		retry.Stderr = logFile
		detachProcessFallback(retry)
		if retryErr := retry.Start(); retryErr != nil {
			return nil, fmt.Errorf("启动后台进程失败: %w（降级重试同样失败: %v）", err, retryErr)
		}
		return retry, nil
	}
}

// detachProcess 设置带 BREAKAWAY 的脱离方式。
func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
	}
}

// detachProcessFallback 设置不带 BREAKAWAY 的降级脱离方式。
//
// 当父进程所在作业不允许 BREAKAWAY_OK 时使用：
// 至少保证子进程不随控制台关闭而收到 Ctrl+C / Ctrl+Break。
func detachProcessFallback(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
}
