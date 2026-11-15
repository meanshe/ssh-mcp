package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
)

// StartHandler 实现 ssh_start：创建或复用 SSH 会话。
func StartHandler(ctx context.Context, rt *Runtime, in contracts.StartInput) (contracts.StartOutput, error) {
	out := contracts.StartOutput{}

	// 参数语义校验（类型校验由 SDK 在进 handler 前完成）。
	if in.Host == "" {
		return failStart(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"host 不能为空", "传入目标主机 IP 或主机名"))
	}
	if in.Port < 0 || in.Port > 65535 {
		return failStart(out, mcperrors.New(mcperrors.CodeInvalidArg,
			fmt.Sprintf("port %d 越界", in.Port), "port 须在 1-65535 之间"))
	}
	if err := validateEnv(in.Env); err != nil {
		return failStart(out, err)
	}
	switch in.StrictHostKey {
	case "", "accept-new", "strict", "off":
	default:
		return failStart(out, mcperrors.New(mcperrors.CodeInvalidArg,
			fmt.Sprintf("strict_host_key=%q 非法", in.StrictHostKey),
			"strict_host_key 只能取 accept-new / strict / off"))
	}

	cfg := rt.Config

	// 解析 host：可能是 IP，也可能是 ~/.ssh/config 里的 Host 别名。
	resolved, err := resolveHost(rt.SSHConfig, in.Host, in.User, in.Port, in.IdentityFile)
	if err != nil {
		return failStart(out, err)
	}
	resolved.applyDefaults(cfg.DefaultUser, cfg.DefaultPort, cfg.IdentityFile)
	if err := resolved.checkPort(); err != nil {
		return failStart(out, err)
	}

	connectTimeout := time.Duration(resolveTimeout(in.ConnectTimeoutS, int(cfg.ConnectTimeout.Seconds()))) * time.Second
	idleTTL := time.Duration(resolveTimeout(in.IdleTTLS, int(cfg.SessionTTL.Seconds()))) * time.Second

	spec := session.Spec{
		Name:           in.Name,
		Host:           resolved.Host,
		Port:           resolved.Port,
		User:           resolved.User,
		IdentityFile:   resolved.IdentityFile,
		Cwd:            defaultCwd(in.Cwd),
		Env:            in.Env,
		ConnectTimeout: connectTimeout,
		IdleTTL:        idleTTL,
		StrictHostKey:  in.StrictHostKey,
		LegacyCompat:   in.LegacyCompat,
		HostKeyAlias:   resolved.HostKeyAlias,
	}

	result, err := rt.Store.AcquireOrCreate(ctx, spec, in.OnExists)
	if err != nil {
		return failStart(out, err)
	}

	info := result.Session.Describe()
	out.OK = true
	out.Session = info.Session
	out.Name = info.Name
	out.Target = info.Target
	out.State = string(info.State)
	out.Created = result.Created
	out.Reused = result.Reused
	out.Rebuilt = result.Rebuilt
	out.Generation = info.Generation
	out.Cwd = info.Cwd
	out.EnvKeys = info.EnvKeys
	out.Alias = resolved.Alias
	out.ResolvedFrom = describeAlias(resolved)
	return out, nil
}

// failStart 填充错误字段并返回错误。
// 错误三要素进 err 文本（SDK 渲染为 IsError 文本块），out 里也带上便于将来结构化。
func failStart(out contracts.StartOutput, err error) (contracts.StartOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
