// Package tools 实现 6 个 MCP 工具的纯业务逻辑。
//
// 本包不 import MCP SDK：所有 handler 都是普通 Go 函数，
// 由 internal/mcp/framework.go 包成闭包后交给 mcp.AddTool。
// 这样工具层可被普通 testing 直接覆盖，且 SDK 代际变化不影响业务代码。
package tools

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
	"github.com/meanshe/ssh-mcp/internal/sshconfig"
	"github.com/meanshe/ssh-mcp/internal/sshx"
)

// Runtime 是工具层可以访问的全部依赖。
type Runtime struct {
	Config     *config.Config
	Store      *session.Store
	KnownHosts *sshx.KnownHostStore

	// SSHConfig 是解析后的 ~/.ssh/config，用于主机别名查找。
	// 加载失败时为 nil，此时 host 参数按字面 IP / 主机名处理。
	SSHConfig *sshconfig.Config
}

// Handler 是每个工具的统一形状：输入 → 输出（错误通过 error 返回）。
type Handler[In any, Out any] func(
	ctx context.Context,
	rt *Runtime,
	in In,
) (Out, error)

// envKeyRE 是合法的环境变量名。
var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// shellQuote 把任意字符串安全地包成单引号形式。
// 单引号内部无法转义，故用 '\” 的经典闭合技巧。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// quoteCwd 为 cd 参数生成安全的 shell 片段。
//
// 单引号会阻止 shell 做 tilde 展开，因此 `cd '~'` 会把字面 "~" 当作
// 目录名并失败（bash: cd: ~: 没有那个文件或目录）。会话默认 cwd 就是 "~"，
// 所以这里把 ~ 改写成 "$HOME"，既保留 home 语义又不破坏转义。
//
// 其余路径仍用单引号包起来，杜绝命令注入。
func quoteCwd(cwd string) string {
	switch cwd {
	case "~":
		return `"$HOME"`
	case "~/":
		return `"$HOME"`
	}
	if strings.HasPrefix(cwd, "~/") {
		// ~/<rest> → "$HOME"/<rest>，rest 仍需转义。
		rest := cwd[2:]
		if rest == "" {
			return `"$HOME"`
		}
		return `"$HOME"/` + shellQuote(rest)
	}
	return shellQuote(cwd)
}

// validateEnv 校验环境变量键名，并拒绝非法键。
func validateEnv(env map[string]string) error {
	for k := range env {
		if !envKeyRE.MatchString(k) {
			return mcperrors.New(mcperrors.CodeInvalidArg,
				fmt.Sprintf("环境变量名 %q 非法", k),
				"环境变量名须以字母或下划线开头，只能包含字母、数字、下划线")
		}
	}
	return nil
}

// buildCommand 生成远端要执行的脚本。
//
// 脚本结构：先 cd，再 export，最后原样执行命令。
// cwd 与 env 值全部经 shellQuote 转义，避免命令注入。
func buildCommand(cwd string, env map[string]string, command string, enforceTimeout bool, timeoutS int, root bool) string {
	var b strings.Builder

	if cwd != "" {
		b.WriteString("cd ")
		b.WriteString(quoteCwd(cwd))
		b.WriteString(" || { echo 'ssh-mcp: cwd unavailable' >&2; exit 250; }\n")
	}

	// env 键按字典序输出，保证同一输入生成同一脚本。
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		b.WriteString("export ")
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(shellQuote(env[k]))
		b.WriteString("\n")
	}

	if root {
		b.WriteString("sudo -n ")
	}

	if enforceTimeout {
		// 整段包进远端 timeout，超时后由远端杀掉进程。
		b.WriteString(fmt.Sprintf("timeout -k 2s %ds sh -c ", timeoutS))
		b.WriteString(shellQuote(command))
		b.WriteString("\n")
		return b.String()
	}

	b.WriteString(command)
	b.WriteString("\n")
	return b.String()
}

// sortStrings 是插入排序，保持输出确定性且避免额外 import。
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// resolveTimeout 归一化超时秒数，未传时用配置默认值。
func resolveTimeout(requested int, fallback int) int {
	if requested > 0 {
		return requested
	}
	if fallback > 0 {
		return fallback
	}
	return 60
}

// defaultCwd 返回会话初始工作目录，未指定时用 "~"。
func defaultCwd(cwd string) string {
	if cwd == "" {
		return "~"
	}
	return cwd
}
