package tools

import (
	"context"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/session"
)

// defaultListLimit 是 ssh_list 默认返回条数。
const defaultListLimit = 50

// ListHandler 实现 ssh_list：列出会话。
func ListHandler(ctx context.Context, rt *Runtime, in contracts.ListInput) (contracts.ListOutput, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}

	all := rt.Store.List(in.IncludeClosed)
	total := len(all)

	if total > limit {
		all = all[:limit]
	}

	out := contracts.ListOutput{
		OK:             true,
		Sessions:       all,
		Total:          total,
		Active:         rt.Store.Count(),
		MaxSessions:    rt.Config.MaxSessions,
		ReaperInterval: int(rt.Config.ReaperInterval.Seconds()),
	}
	if out.Sessions == nil {
		out.Sessions = []session.Info{}
	}
	return out, nil
}
