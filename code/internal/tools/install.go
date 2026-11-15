package tools

import (
	"context"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/install"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
)

// InstallHandler 实现 ssh_install：构建 SSH 免密登录。
func InstallHandler(ctx context.Context, rt *Runtime, in contracts.InstallInput) (contracts.InstallOutput, error) {
	out := contracts.InstallOutput{}

	// 密码字段显式废弃：给出可操作的提示，而不是含义不明的 schema 错误。
	if in.Password != "" {
		return failInstall(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"password 参数已废弃",
			"改用一次性环境变量 SSH_MCP_BOOTSTRAP_PASSWORD，或按 manual_command 在目标机人工执行一次"))
	}
	if in.Host == "" {
		return failInstall(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"host 不能为空", "传入目标主机 IP 或主机名"))
	}
	if in.Port < 0 || in.Port > 65535 {
		return failInstall(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"port 越界", "port 须在 1-65535 之间"))
	}

	// 解析 host：可能是 IP，也可能是 ~/.ssh/config 里的 Host 别名。
	// 只继承 user / port；私钥路径由 install 独占 —— 继承 ssh_config 的
	// IdentityFile 会覆盖用户已有密钥，属于危险操作。
	resolved, err := resolveHost(rt.SSHConfig, in.Host, in.User, in.Port, "")
	if err != nil {
		return failInstall(out, err)
	}
	resolved.applyDefaults(rt.Config.DefaultUser, rt.Config.DefaultPort, rt.Config.IdentityFile)
	if err := resolved.checkPort(); err != nil {
		return failInstall(out, err)
	}

	inst := install.New(rt.Config)
	res, err := inst.Run(ctx, install.Options{
		Host:              resolved.Host,
		User:              resolved.User,
		Port:              resolved.Port,
		KeyPath:           in.KeyPath,
		KeyType:           in.KeyType,
		Force:             in.Force,
		VerifyOnly:        in.VerifyOnly,
		BootstrapPassword: rt.Config.BootstrapPassword,
	})
	if err != nil {
		return failInstall(out, err)
	}

	out.OK = true
	out.KeyPath = res.KeyPath
	out.PublicKey = res.PublicKey
	out.FingerprintSHA256 = res.FingerprintSHA256
	out.Installed = res.Installed
	out.Verified = res.Verified
	out.Method = res.Method
	out.ManualCommand = res.ManualCommand
	out.NextAction = res.NextAction
	out.Hints = res.Hints
	return out, nil
}

// failInstall 填充错误字段并返回错误。
func failInstall(out contracts.InstallOutput, err error) (contracts.InstallOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
