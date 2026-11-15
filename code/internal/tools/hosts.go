package tools

import (
	"context"
	"strings"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
)

// HostsHandler 实现 ssh_hosts：列出 ~/.ssh/config 里的主机别名。
//
// 这是一个纯查询工具：只报告配置文件里实际存在的条目，
// 不做连接、不做任何推断或诊断。
func HostsHandler(ctx context.Context, rt *Runtime, in contracts.HostsInput) (contracts.HostsOutput, error) {
	out := contracts.HostsOutput{OK: true, Hosts: []contracts.HostsEntry{}}

	if rt.SSHConfig == nil {
		out.Config = rt.Config.SSHConfigFile
		out.Hosts = []contracts.HostsEntry{}
		return out, nil
	}
	out.Config = rt.SSHConfig.Path()

	query := strings.TrimSpace(strings.ToLower(in.Query))
	for _, e := range rt.SSHConfig.List() {
		if query != "" && !strings.Contains(strings.ToLower(e.Alias), query) {
			continue
		}
		out.Hosts = append(out.Hosts, contracts.HostsEntry{
			Alias:        e.Alias,
			HostName:     e.HostName,
			User:         e.User,
			Port:         e.Port,
			IdentityFile: e.IdentityFile,
			HostKeyAlias: e.HostKeyAlias,
			Source:       e.Source,
		})
	}
	out.Total = len(out.Hosts)
	return out, nil
}

// failHosts 填充错误字段并返回错误。
func failHosts(out contracts.HostsOutput, err error) (contracts.HostsOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
