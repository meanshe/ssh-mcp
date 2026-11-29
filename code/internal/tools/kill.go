package tools

import (
	"context"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
)

// KillHandler 实现 ssh_kill：强制关闭池化 SSH 会话。
//
// 与 ssh_close 的差别：
//   - ssh_close 走正常关闭流程，保留会话历史记录，可被 ssh_list 查询；
//   - ssh_kill 是"强制"语义：先尽力杀掉远端进程组，再关闭连接，
//     适合远端跑着长时间任务、不想等它自己退出的场景。
//
// 杀远端进程组是尽力而为：拿不到 PGID 时降级为杀单个 PID，
// 都拿不到时如实告知用户"远端可能仍在运行"。
func KillHandler(ctx context.Context, rt *Runtime, in contracts.KillInput) (contracts.KillOutput, error) {
	out := contracts.KillOutput{
		Killed:         []string{},
		RemoteSignaled: []string{},
		NotFound:       []string{},
	}

	if !in.All && in.Session == "" {
		return failKill(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"session 与 all 至少要传一个",
			"传 session 强制关闭指定会话，或传 all=true 强制关闭全部活动会话"))
	}

	if in.All {
		infos := rt.Store.List(false)
		for _, info := range infos {
			sess := rt.Store.Resolve(info.Session)
			if sess == nil {
				out.NotFound = append(out.NotFound, info.Session)
				continue
			}
			if killSessionProcessGroup(ctx, sess) {
				out.RemoteSignaled = append(out.RemoteSignaled, info.Session)
			}
			if _, err := rt.Store.Close(ctx, info.Session, session.CloseOptions{
				Force:  true,
				Reason: "killed",
			}); err != nil {
				out.NotFound = append(out.NotFound, info.Session)
				continue
			}
			out.Killed = append(out.Killed, info.Session)
		}
		out.OK = true
		return out, nil
	}

	sess := rt.Store.Resolve(in.Session)
	if sess == nil {
		out.NotFound = append(out.NotFound, in.Session)
		return failKill(out, mcperrors.New(mcperrors.CodeSessionNotFound,
			"会话不存在: "+in.Session,
			"用 ssh_list 查看现存会话"))
	}

	if st := sess.State(); st == session.StateClosed || st == session.StateClosing {
		out.NotFound = append(out.NotFound, in.Session)
		out.OK = true
		return out, nil
	}

	if killSessionProcessGroup(ctx, sess) {
		out.RemoteSignaled = append(out.RemoteSignaled, sess.ID())
	}

	if _, err := rt.Store.Close(ctx, in.Session, session.CloseOptions{
		Force:  true,
		Reason: "killed",
	}); err != nil {
		return failKill(out, err)
	}

	out.Killed = append(out.Killed, sess.ID())
	out.OK = true
	return out, nil
}

// killSessionProcessGroup 尽力杀掉会话里正在跑的远端进程组。
//
// 走传输层的 KillRemote：它读远端记录的 PGID，向整个进程组发 SIGHUP；
// PGID 不可用时降级为杀单个 PID。
//
// 传输层在动手前会校验进程身份（PID + 启动时间 + boot_id），
// 确认目标仍是当初那个进程，避免 PID 复用导致误杀无关进程。
//
// 返回 SIGHUP 是否成功送达。失败不阻断关闭流程：连接本来就要断，
// 但返回值会如实反映在 KillOutput.RemoteSignaled 中，供调用方判断是否需兜底。
func killSessionProcessGroup(ctx context.Context, sess *session.Session) bool {
	tr := sess.Transport()
	if tr == nil || !tr.IsAlive() {
		return false
	}
	return tr.KillRemote(ctx, pgidFilePath(sess), pidFilePath(sess), metaFilePath(sess))
}

// failKill 填充错误字段并返回错误。
func failKill(out contracts.KillOutput, err error) (contracts.KillOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
