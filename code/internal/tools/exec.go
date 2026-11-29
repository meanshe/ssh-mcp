package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
)

// ExecHandler 实现 ssh_exec：在指定会话内执行命令。
func ExecHandler(ctx context.Context, rt *Runtime, in contracts.ExecInput) (contracts.ExecOutput, error) {
	out := contracts.ExecOutput{}

	if in.Session == "" {
		return failExec(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"session 不能为空", "传入会话 id 或名称，可用 ssh_list 查询"))
	}
	if in.Command == "" {
		return failExec(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"command 不能为空", "传入要在远端执行的命令"))
	}
	if err := validateEnv(in.Env); err != nil {
		return failExec(out, err)
	}

	sess := rt.Store.Resolve(in.Session)
	if sess == nil {
		return failExec(out, mcperrors.New(mcperrors.CodeSessionNotFound,
			fmt.Sprintf("会话 %q 不存在", in.Session),
			"用 ssh_list 查看现存会话，或用 ssh_start 创建"))
	}

	switch sess.State() {
	case session.StateClosed, session.StateClosing:
		return failExec(out, mcperrors.New(mcperrors.CodeSessionClosed,
			fmt.Sprintf("会话 %q 已关闭", in.Session),
			"用 ssh_start 同名重建会话"))
	case session.StateDead:
		// 断线后同名重建，保留 name/cwd/env。
		res, err := rt.Store.AcquireOrCreate(ctx, sess.Spec(), "reuse")
		if err != nil {
			return failExec(out, mcperrors.New(mcperrors.CodeTransportLost,
				fmt.Sprintf("会话 %q 断线且重建失败", in.Session),
				"检查目标机可达性后，用 ssh_start 同名重建").WithDetail(err.Error()))
		}
		sess = res.Session
	}

	// 同会话串行：保证执行序列、cwd 状态与输出缓冲互不干扰。
	sess.ExecMutex().Lock()
	defer sess.ExecMutex().Unlock()

	// ready → busy：执行期间会话不被 reaper 回收，并刷新空闲计时。
	// 若会话在等待锁期间被关闭或断开，MarkBusy 返回 false，按断线处理。
	if !sess.MarkBusy() {
		switch sess.State() {
		case session.StateClosed, session.StateClosing:
			return failExec(out, mcperrors.New(mcperrors.CodeSessionClosed,
				fmt.Sprintf("会话 %q 已关闭", in.Session),
				"用 ssh_start 同名重建会话"))
		default:
			return failExec(out, mcperrors.New(mcperrors.CodeTransportLost,
				fmt.Sprintf("会话 %q 连接不可用", in.Session),
				"用 ssh_start 同名重建会话"))
		}
	}
	defer sess.MarkIdle()

	timeoutS := resolveTimeout(in.TimeoutS, int(rt.Config.ExecTimeout.Seconds()))

	// cwd：本次显式指定优先，否则沿用会话当前目录。
	cwd := sess.Cwd()
	if in.Cwd != "" {
		cwd = in.Cwd
	}

	// env：会话级变量 + 本次追加（本次优先）。
	env := sess.Env()
	for k, v := range in.Env {
		env[k] = v
	}

	script := buildCommand(cwd, env, in.Command, in.EnforceTimeout, timeoutS, in.Root)

	maxBytes := in.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = rt.Config.MaxOutputBytes
	}

	// 本地等待预算：timeoutMs 优先，其次兼容字段 timeout_s，最后配置默认值。
	// 传 0 表示禁用本地等待上限（让命令跑到底，只受调用方 ctx 约束）。
	timeoutMs := resolveTimeoutMs(in.TimeoutMs, in.TimeoutS, rt.Config)
	var timeout time.Duration
	if timeoutMs > 0 {
		timeout = time.Duration(timeoutMs) * time.Millisecond
	}

	// wrap=true：命令被包进独立进程组，本地超时/取消时可整组 SIGHUP。
	// 副作用是远端多跑一层 wrapper 壳，但退出码由 wait 原样透传。
	res, err := execOnRemote(ctx, sess, rt.Config, script, timeout, true, maxBytes)
	if err != nil {
		// 传输层错误：断线会中止在途执行。
		e := mcperrors.From(err)
		if e.Code == mcperrors.CodeInternal {
			e = mcperrors.New(mcperrors.CodeTransportLost,
				fmt.Sprintf("会话 %q 的连接不可用", in.Session),
				"用 ssh_start 同名重建会话").WithDetail(err.Error())
		}
		return failExec(out, e)
	}

	out.OK = res.OK
	out.Session = sess.ID()
	out.RC = res.RC
	out.Command = in.Command
	out.Stdout = res.Stdout
	out.Stderr = res.Stderr
	out.StdoutBytes = len(res.Stdout)
	out.StderrBytes = len(res.Stderr)
	out.DurationMs = res.DurationMs
	out.TimedOut = res.TimedOut
	out.Killed = res.Killed
	out.Truncated = res.Truncated
	out.Cwd = cwd

	if res.TimedOut {
		out.Code = string(mcperrors.CodeExecTimeout)
		out.Message = fmt.Sprintf("命令超时（%dms）", timeoutMs)
		if res.Killed {
			out.Hint = "已关闭本地通道，并向远端进程组发送 SIGHUP；远端进程通常随之退出"
		} else {
			out.Hint = "已关闭本地通道；未能向远端进程组发送 SIGHUP，远端进程可能仍在运行，可稍后用 ssh_exec 检查"
		}
	}

	// cwd 写回：成功且未显式关闭时生效。
	persist := true
	if in.PersistCwd != nil {
		persist = *in.PersistCwd
	}
	if persist && res.OK && in.Cwd != "" {
		sess.SetCwd(in.Cwd)
	}

	sess.IncrementExecCount()
	return out, nil
}

// failExec 填充错误字段并返回错误。
func failExec(out contracts.ExecOutput, err error) (contracts.ExecOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
