package tools

import (
	"fmt"
	"strings"

	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/sshconfig"
)

// resolvedHost 是把 host 参数解析成实际连接参数后的结果。
type resolvedHost struct {
	// Alias 是命中的 ssh_config 别名；未命中时为空。
	Alias string
	// Host 是实际要连接的主机（IP 或主机名）。
	Host string
	// Port 是实际端口。
	Port int
	// User 是实际登录用户名；空表示调用方未指定、也未从 config 取到。
	User string
	// IdentityFile 是实际私钥路径；空表示沿用配置默认值。
	IdentityFile string
	// HostKeyAlias 是 known_hosts 记录键别名；空表示用 host:port。
	HostKeyAlias string
	// FromConfig 表示参数命中了 ssh_config。
	FromConfig bool
}

// resolveHost 把 ssh_start / ssh_install 的 host 参数解析为实际连接参数。
//
// 优先级（高到低）：
//  1. 调用方显式传入的 user / port / identity_file
//  2. ssh_config 中该别名（或 Host * 通配块）的配置
//  3. 全局配置默认值
//
// host 既可以是 IP，也可以是 ssh_config 里的 Host 别名。
// 解析别名不会改动任何全局默认值 —— 别名只影响本次会话。
func resolveHost(sshCfg *sshconfig.Config, host, user string, port int, identityFile string) (*resolvedHost, error) {
	res := &resolvedHost{
		Host:         host,
		Port:         port,
		User:         user,
		IdentityFile: identityFile,
	}

	entry, ok := sshCfg.Lookup(host)
	if !ok {
		// 不是配置里的真实别名：按字面 IP / 主机名处理。
		// 但 Host * / 全局块里的 User / Port / IdentityFile 仍然继承，
		// 这与 OpenSSH 一致 —— Lookup 在这种情况下仍会带回这些参数。
		if entry != nil {
			if res.Port == 0 {
				res.Port = entry.Port
			}
			if res.User == "" {
				res.User = entry.User
			}
			if res.IdentityFile == "" {
				res.IdentityFile = entry.IdentityFile
			}
			res.HostKeyAlias = entry.HostKeyAlias
		}
		return res, nil
	}

	res.Alias = entry.Alias
	res.FromConfig = true

	// 显式传入的参数优先于 config；未传的才继承 config 的值。
	if res.Port == 0 {
		res.Port = entry.Port
	}
	if res.User == "" {
		res.User = entry.User
	}
	if res.IdentityFile == "" {
		res.IdentityFile = entry.IdentityFile
	}
	res.HostKeyAlias = entry.HostKeyAlias

	// HostName 只在字面量块里出现时才采纳 —— 通配块（如 Host *）里的
	// HostName 会把 IP 直连改道到别处，属于危险的隐式行为。
	// User / Port / IdentityFile 仍然继承，这与 OpenSSH 的取值优先级一致。
	if entry.HostNameLiteral && !isIPLike(host) {
		res.Host = entry.Target()
	}

	return res, nil
}

// applyDefaults 把解析结果补齐为可直接建连的参数。
//
// defaultUser / defaultPort / defaultIdentity 是全局默认值，
// 仅在解析结果里对应字段为空时生效。
func (r *resolvedHost) applyDefaults(defaultUser string, defaultPort int, defaultIdentity string) {
	if r.Host == "" {
		r.Host = "localhost"
	}
	if r.Port == 0 {
		r.Port = defaultPort
	}
	if r.User == "" {
		r.User = defaultUser
	}
	if r.IdentityFile == "" {
		r.IdentityFile = defaultIdentity
	}
}

// checkPort 校验解析后的端口是否合法。
func (r *resolvedHost) checkPort() error {
	if r.Port <= 0 || r.Port > 65535 {
		return mcperrors.New(mcperrors.CodeInvalidArg,
			fmt.Sprintf("port %d 越界", r.Port),
			"port 须在 1-65535 之间")
	}
	return nil
}

// describeAlias 给出别名解析的可读说明，供工具返回给调用方。
func describeAlias(r *resolvedHost) string {
	if r == nil || r.Alias == "" {
		return ""
	}
	return fmt.Sprintf("主机别名 %q → %s@%s:%d", r.Alias, r.User, r.Host, r.Port)
}

// isIPLike 判断字符串是否像 IP 地址。
//
// 用于区分「调用方直接给了 IP」与「调用方给的是 ssh_config 别名」：
// IP 不可能是 Host 别名，其 HostName 不应被 config 改写。
func isIPLike(s string) bool {
	if s == "" {
		return false
	}
	// IPv4：四段数字。
	parts := strings.Split(s, ".")
	if len(parts) == 4 {
		for _, p := range parts {
			if p == "" || len(p) > 3 {
				return false
			}
			for _, r := range p {
				if r < '0' || r > '9' {
					return false
				}
			}
		}
		return true
	}
	// IPv6：含冒号。
	return strings.Contains(s, ":")
}
