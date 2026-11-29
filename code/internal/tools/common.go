package tools

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
	"github.com/meanshe/ssh-mcp/internal/sshx"
)

// ---------------------------------------------------------------------------
// 会话解析：所有会话相关工具的公共前置逻辑
// ---------------------------------------------------------------------------

// resolveSession 按 id 或名称解析会话，并对断线会话做同名重建。
//
// 返回的会话一定处于可用状态（ready/busy）；已关闭的会话会直接报错，
// 断线的会话会被重建后返回。
func resolveSession(ctx context.Context, rt *Runtime, ref string) (*session.Session, error) {
	if ref == "" {
		return nil, mcperrors.New(mcperrors.CodeInvalidArg,
			"session 不能为空", "传入会话 id 或名称，可用 ssh_list 查询")
	}

	sess := rt.Store.Resolve(ref)
	if sess == nil {
		return nil, mcperrors.New(mcperrors.CodeSessionNotFound,
			fmt.Sprintf("会话 %q 不存在", ref),
			"用 ssh_list 查看现存会话，或用 ssh_start 创建")
	}

	switch sess.State() {
	case session.StateClosed, session.StateClosing:
		return nil, mcperrors.New(mcperrors.CodeSessionClosed,
			fmt.Sprintf("会话 %q 已关闭", ref),
			"用 ssh_start 同名重建会话")
	case session.StateDead:
		// 断线后同名重建，保留 name/cwd/env。
		res, err := rt.Store.AcquireOrCreate(ctx, sess.Spec(), "reuse")
		if err != nil {
			return nil, mcperrors.New(mcperrors.CodeTransportLost,
				fmt.Sprintf("会话 %q 断线且重建失败", ref),
				"检查目标机可达性后，用 ssh_start 同名重建").WithDetail(err.Error())
		}
		return res.Session, nil
	}

	return sess, nil
}

// lockSession 锁定会话的执行序列并把会话置为 busy。
//
// 同会话串行：保证执行序列、cwd 状态与输出缓冲互不干扰。
// 返回的 unlock 函数负责把会话退回 ready 状态。
func lockSession(sess *session.Session) (func(), error) {
	sess.ExecMutex().Lock()

	if !sess.MarkBusy() {
		sess.ExecMutex().Unlock()
		switch sess.State() {
		case session.StateClosed, session.StateClosing:
			return nil, mcperrors.New(mcperrors.CodeSessionClosed,
				fmt.Sprintf("会话 %q 已关闭", sess.Name()),
				"用 ssh_start 同名重建会话")
		default:
			return nil, mcperrors.New(mcperrors.CodeTransportLost,
				fmt.Sprintf("会话 %q 连接不可用", sess.Name()),
				"用 ssh_start 同名重建会话")
		}
	}

	return func() {
		sess.MarkIdle()
		sess.ExecMutex().Unlock()
	}, nil
}

// ---------------------------------------------------------------------------
// 超时解析
// ---------------------------------------------------------------------------

// defaultExecTimeoutMs 是 ssh_exec 的默认本地等待预算：120 秒。
const defaultExecTimeoutMs = 120000

// resolveTimeoutMs 归一化本地等待预算（毫秒），返回三态语义。
//
// 优先级：显式 timeoutMs > 兼容字段 timeout_s * 1000 > 配置默认值。
//
// 返回值：
//   - >  0：使用该毫秒数作为本地等待上限；
//   - == 0：禁用本地等待上限（调用方应让 Exec 不设超时）。
//
// timeoutMs 必须是指针才能区分"未传"与"显式传 0"：
// 未传要走配置默认值，显式传 0 则是"不要上限"，两者语义完全相反。
func resolveTimeoutMs(timeoutMs *int, timeoutS int, cfg *config.Config) int {
	if timeoutMs != nil {
		if *timeoutMs < 0 {
			return defaultExecTimeoutMs
		}
		return *timeoutMs
	}
	if timeoutS > 0 {
		return timeoutS * 1000
	}
	if cfg != nil && cfg.ExecTimeout > 0 {
		// 配置的 ExecTimeout 以秒为单位，向下取整到毫秒。
		ms := int(cfg.ExecTimeout.Milliseconds())
		if ms <= 0 {
			ms = defaultExecTimeoutMs
		}
		return ms
	}
	return defaultExecTimeoutMs
}

// ---------------------------------------------------------------------------
// 进程组包装：让超时/取消能真正杀掉远端进程组
// ---------------------------------------------------------------------------

// pgidFilePath 返回记录进程组 ID 的远端文件路径。
//
// 路径与会话 id 绑定，避免并发执行互相覆盖。
func pgidFilePath(sess *session.Session) string {
	return fmt.Sprintf("/tmp/.ssh-mcp-%s.pgid", sess.ID())
}

// pidFilePath 返回记录命令进程 PID 的远端文件路径。
func pidFilePath(sess *session.Session) string {
	return fmt.Sprintf("/tmp/.ssh-mcp-%s.pid", sess.ID())
}

// metaFilePath 返回记录进程身份元数据的远端文件路径。
//
// 元数据除 PID/PGID 外还记录进程启动时间（/proc/<pid>/stat 的第 20 个字段）
// 与 boot_id（/proc/sys/kernel/random/boot_id）。二者的作用是：
// kill 之前先确认"这个 PID 还是不是当初那个进程"，从而避免 PID 复用时误杀。
func metaFilePath(sess *session.Session) string {
	return fmt.Sprintf("/tmp/.ssh-mcp-%s.meta", sess.ID())
}

// wrapProcessGroup 把命令包进独立进程组，并把进程身份记录到文件。
//
// 生成的脚本结构：
//
//	rm -f <pgidfile> <pidfile> <metafile>
//	set -m 2>/dev/null || true
//	(
//	<cmd>
//	) &
//	child=$!
//	set +m 2>/dev/null || true
//	echo $child > <pgidfile>
//	echo $child > <pidfile>
//	<把 pid/pgid/start/boot 写进 metafile>
//	wait $child 2>/dev/null
//	rc=$?
//	rm -f <pgidfile> <pidfile> <metafile>
//	exit $rc
//
// 关键点：
//   - set -m 打开 job control，后台任务因此获得独立的进程组（PGID == PID），
//     这样 kill -HUP -<pgid> 能一次干掉整棵子进程树。
//   - 紧接着 set +m 关掉 job control，避免 shell 向 stderr 打印
//     "[1] + Done" 之类的作业通知，污染命令的 stderr 输出。
//   - wait $child 2>/dev/null：bash 在进程组被 SIGHUP 后会打印
//     "Hangup" 作业通知，这条通知属于 wrapper 的副产物，必须丢掉；
//     而子进程自己的 stderr 是通过继承的 fd 直通的，不受影响。
//     wait 仍然返回被等待命令的真实退出码，随后用 exit $rc 原样透传。
//   - set -m / set +m 在 dash / ash / bash 上行为一致；
//     若某个 shell 不支持，2>/dev/null 吞掉报错并退化为普通后台执行，
//     此时 PGID 不可靠，kill 会降级为杀单个 PID。
//   - PID 文件记录的是 $child（被包裹的命令），而不是 wrapper 自己的 $$。
//     记错会导致 kill 打在 wrapper 壳上，真正的命令进程活下来。
//   - 元数据在命令正常结束后被清理；命令被本地超时打断时 shell 可能来不及清理，
//     此时靠启动时间校验避免误杀复用 PID。
//   - 用子 shell ( ) 而不是 { }：命令里的 cd / export 只影响子 shell，
//     不会污染 wrapper 自身的工作目录。
//
// 之所以不用 setsid：busybox 的 setsid 不保证支持 --wait，
// 一旦缺少 --wait 就会丢掉真实退出码，而退出码是本项目契约的一部分。
func wrapProcessGroup(command, pgidFile, pidFile, metaFile string) string {
	return fmt.Sprintf(`rm -f %s %s %s
set -m 2>/dev/null || true
(
%s
) &
child=$!
set +m 2>/dev/null || true
echo $child > %s
echo $child > %s
ssh_mcp_stat=$(cat /proc/$child/stat 2>/dev/null)
ssh_mcp_rest=${ssh_mcp_stat##*") "}
set -f
set -- $ssh_mcp_rest
ssh_mcp_pgrp=$3
ssh_mcp_start=${20}
set +f
ssh_mcp_boot=$(cat /proc/sys/kernel/random/boot_id 2>/dev/null)
printf 'pid=%%s\npgid=%%s\nstart=%%s\nboot=%%s\n' "$child" "$ssh_mcp_pgrp" "$ssh_mcp_start" "$ssh_mcp_boot" > %s
wait $child 2>/dev/null
ssh_mcp_rc=$?
rm -f %s %s %s
exit $ssh_mcp_rc
`,
		shellQuote(pgidFile), shellQuote(pidFile), shellQuote(metaFile),
		command,
		shellQuote(pgidFile), shellQuote(pidFile), shellQuote(metaFile),
		shellQuote(pgidFile), shellQuote(pidFile), shellQuote(metaFile))
}

// execOnRemote 是工具层执行远端命令的统一入口。
//
// 它负责：进程组包装、超时预算、取消传播，以及把传输层结果整理成
// (rc, stdout, stderr, timedOut, killed)。
type remoteOutcome struct {
	RC         int
	Stdout     string
	Stderr     string
	OK         bool
	TimedOut   bool
	Killed     bool
	Truncated  bool
	DurationMs int64
}

// execOnRemote 在会话内执行一段远端脚本。
//
// wrap 为 true 时把命令包进独立进程组（用于 ssh_exec 这类需要被杀掉的场景）；
// 文件类工具用 false，因为它们是短命令且不需要杀进程组。
func execOnRemote(
	ctx context.Context,
	sess *session.Session,
	cfg *config.Config,
	script string,
	timeout time.Duration,
	wrap bool,
	maxOutputBytes int,
) (remoteOutcome, error) {
	pgidFile := pgidFilePath(sess)
	pidFile := pidFilePath(sess)
	metaFile := metaFilePath(sess)

	if wrap {
		script = wrapProcessGroup(script, pgidFile, pidFile, metaFile)
	}

	maxBytes := maxOutputBytes
	if maxBytes <= 0 && cfg != nil {
		maxBytes = cfg.MaxOutputBytes
	}

	opts := sshx.ExecOptions{
		Timeout:        timeout,
		MaxOutputBytes: maxBytes,
		PgidFile:       pgidFile,
		PidFile:        pidFile,
		MetaFile:       metaFile,
	}

	callID, execCtx, cancel := sess.AcquireExec(ctx)
	defer cancel()
	defer sess.ReleaseExec(callID)

	res, err := sess.Transport().Exec(execCtx, script, opts)
	if err != nil {
		return remoteOutcome{}, err
	}

	return remoteOutcome{
		RC:         res.RC,
		Stdout:     res.Stdout,
		Stderr:     res.Stderr,
		OK:         res.OK,
		TimedOut:   res.TimedOut,
		Killed:     res.Killed,
		Truncated:  res.Truncated,
		DurationMs: res.DurationMs,
	}, nil
}

// execWithInput 在会话内执行远端命令，并把 stdin 的内容送入远端标准输入。
//
// 用于文件上传：远端 `cat > 文件` 从 stdin 取内容。
// 内容以原始字节流传输，因此不受命令长度限制，也不必做 base64 转义。
//
// wrap 为 true 时同样包进进程组：上传大文件可能超过本地等待预算，
// 需要能整组杀掉，否则远端会残留 cat 进程。
func execWithInput(
	ctx context.Context,
	sess *session.Session,
	cfg *config.Config,
	script string,
	stdin io.Reader,
	timeout time.Duration,
	wrap bool,
) (remoteOutcome, error) {
	maxBytes := 0
	if cfg != nil {
		maxBytes = cfg.MaxOutputBytes
	}

	pgidFile := pgidFilePath(sess)
	pidFile := pidFilePath(sess)
	metaFile := metaFilePath(sess)

	if wrap {
		script = wrapProcessGroup(script, pgidFile, pidFile, metaFile)
	}

	opts := sshx.ExecOptions{
		Timeout:        timeout,
		MaxOutputBytes: maxBytes,
		PgidFile:       pgidFile,
		PidFile:        pidFile,
		MetaFile:       metaFile,
	}

	callID, execCtx, cancel := sess.AcquireExec(ctx)
	defer cancel()
	defer sess.ReleaseExec(callID)

	res, err := sess.Transport().ExecWithInput(execCtx, script, stdin, opts)
	if err != nil {
		return remoteOutcome{}, err
	}

	return remoteOutcome{
		RC:         res.RC,
		Stdout:     res.Stdout,
		Stderr:     res.Stderr,
		OK:         res.OK,
		TimedOut:   res.TimedOut,
		Killed:     res.Killed,
		Truncated:  res.Truncated,
		DurationMs: res.DurationMs,
	}, nil
}

// ---------------------------------------------------------------------------
// 远端错误归一化
// ---------------------------------------------------------------------------
// wrapExecError 把传输层错误翻译成带码的业务错误。
//
// 断线类错误统一映射为 TRANSPORT_LOST，并给出重建会话的提示。
func wrapExecError(err error, sess *session.Session) error {
	if err == nil {
		return nil
	}
	e := mcperrors.From(err)
	if e.Code == mcperrors.CodeInternal {
		return mcperrors.New(mcperrors.CodeTransportLost,
			fmt.Sprintf("会话 %q 的连接不可用", sess.Name()),
			"用 ssh_start 同名重建会话").WithDetail(err.Error())
	}
	return e
}

// remoteError 把远端命令的非零退出码翻译成带码的业务错误。
//
// rc 为 0 时返回 nil。常见退出码有明确语义，其余归为通用失败。
func remoteError(op, path string, rc int, stderr string) error {
	detail := trimTail(stderr)
	switch rc {
	case 1:
		return mcperrors.New(mcperrors.CodeSyncFailed,
			fmt.Sprintf("%s 失败：%s", op, path),
			"确认路径存在、权限正确").WithDetail(detail)
	case 2:
		return mcperrors.New(mcperrors.CodeInvalidArg,
			fmt.Sprintf("%s 的参数非法：%s", op, path),
			"检查路径是否正确").WithDetail(detail)
	default:
		return mcperrors.New(mcperrors.CodeSyncFailed,
			fmt.Sprintf("%s 失败：%s（退出码 %d）", op, path, rc),
			"查看 stderr 了解具体原因").WithDetail(detail)
	}
}

// trimTail 去掉尾部换行并限制长度，避免错误信息过长。
func trimTail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		return s[:400] + "…(truncated)"
	}
	return s
}
