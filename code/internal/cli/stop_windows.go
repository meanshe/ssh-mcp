//go:build windows

package cli

import (
	"fmt"
	"os/exec"
	"strconv"
	"time"

	"golang.org/x/sys/windows"
)

// stillActive 是 Win32 的 STILL_ACTIVE(259)。
//
// x/sys/windows 没有导出该常量，但它由 Win32 头文件固定为 259。
const stillActive = 259

// terminateProcess 请求进程退出。
//
// Windows 没有 SIGTERM，os.Process.Signal 只支持 Kill（SIGKILL 等价），
// 直接 Kill 会跳过服务端的优雅关闭流程 —— SSH 会话来不及关闭，
// 连接会留到 TCP 超时。
//
// 这里用 taskkill 不带 /F：它会先尝试温和地终止进程，
// 服务端的信号处理能跑完清理逻辑。只有温和终止失败才升级到 /F。
func terminateProcess(pid int) error {
	pidStr := strconv.Itoa(pid)

	// 先温和终止：/T 连带子进程，不加 /F。
	if err := exec.Command("taskkill", "/PID", pidStr, "/T").Run(); err == nil {
		return nil
	}

	// 温和终止失败，升级为强制终止。
	if err := exec.Command("taskkill", "/PID", pidStr, "/T", "/F").Run(); err != nil {
		return fmt.Errorf("终止进程 %d 失败: %w", pid, err)
	}
	// 给内核一点回收时间，避免调用方紧接着读 pid 文件时进程还没退出。
	time.Sleep(200 * time.Millisecond)
	return nil
}

// processAlive 判断进程是否仍在运行。
//
// Windows 上 os.FindProcess 始终返回成功，无法据此判断存活。
//
// 这里直接用 Win32 API 打开进程句柄并读取退出码：
// 打开失败说明进程已不存在（ERROR_INVALID_PARAMETER）；
// 打开成功但退出码是 STILL_ACTIVE，说明进程还活着。
//
// 不使用 tasklist + 文本匹配，因为 tasklist 无匹配时输出的是
// 本地化提示语（中文/英文/其他语种都可能），依赖文案匹配很脆弱。
func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		// 进程不存在，或权限不足。视为已退出 —— stop 的语义是"确保它停了"。
		return false
	}
	defer windows.CloseHandle(h)

	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	// STILL_ACTIVE(259) 表示进程仍在运行；其他值是退出码。
	return code == stillActive
}
