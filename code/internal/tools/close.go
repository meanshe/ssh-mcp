package tools

import (
	"context"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
)

// CloseHandler 实现 ssh_close：关闭一个或全部会话。
func CloseHandler(ctx context.Context, rt *Runtime, in contracts.CloseInput) (contracts.CloseOutput, error) {
	out := contracts.CloseOutput{
		Closed:        []session.CloseReport{},
		AlreadyClosed: []string{},
		NotFound:      []string{},
	}

	if !in.All && in.Session == "" {
		return failClose(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"session 与 all 至少要传一个",
			"传 session 关闭指定会话，或传 all=true 关闭全部活动会话"))
	}

	opts := session.CloseOptions{Force: in.Force, Reason: "requested"}

	if in.All {
		infos := rt.Store.List(false)
		for _, info := range infos {
			report, err := rt.Store.Close(ctx, info.Session, opts)
			if err != nil {
				out.NotFound = append(out.NotFound, info.Session)
				continue
			}
			out.Closed = append(out.Closed, *report)
		}
		out.OK = true
		return out, nil
	}

	sess := rt.Store.Resolve(in.Session)
	if sess == nil {
		out.NotFound = append(out.NotFound, in.Session)
		return failClose(out, mcperrors.New(mcperrors.CodeSessionNotFound,
			"会话不存在: "+in.Session,
			"用 ssh_list 查看现存会话"))
	}

	if st := sess.State(); st == session.StateClosed || st == session.StateClosing {
		out.AlreadyClosed = append(out.AlreadyClosed, in.Session)
		out.OK = true
		return out, nil
	}

	report, err := rt.Store.Close(ctx, in.Session, opts)
	if err != nil {
		return failClose(out, err)
	}
	out.Closed = append(out.Closed, *report)
	out.OK = true
	return out, nil
}

// failClose 填充错误字段并返回错误。
func failClose(out contracts.CloseOutput, err error) (contracts.CloseOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
