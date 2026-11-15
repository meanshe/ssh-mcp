package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/tools"
	"github.com/meanshe/ssh-mcp/internal/version"
)

// Implementation 是本 MCP Server 的身份标识。
const (
	ServerName = "ssh-mcp"
)

// ServerVersion 是本 MCP Server 对外声明的版本号。
//
// 与命令行 `ssh-mcp version` 用同一份来源（internal/version），
// 避免两处版本号漂移。
var ServerVersion = version.Version

// StdioTransport 是 SDK 的 stdio 传输，供 main 装配时引用。
type StdioTransport = sdk.StdioTransport

// New 装配 MCP Server：注册 6 个工具并设置统一错误边界。
//
// 这是本项目唯一 import MCP SDK 的文件。internal/tools/ 下的纯业务
// handler 与 internal/session/ 完全不依赖 SDK，SDK 代际变化只影响这里。
func New(rt *tools.Runtime) (*sdk.Server, error) {
	srv := sdk.NewServer(&sdk.Implementation{
		Name:    ServerName,
		Version: ServerVersion,
	}, nil)

	register(srv, rt, "ssh_start",
		"创建或复用 SSH 会话。同一 name 的会话会被复用，断线后同名调用可重建连接并保留 cwd/env。"+
			"host 可以填 IP，也可以填 ~/.ssh/config 里的 Host 别名（如 dev），会自动解析成实际地址、用户、端口与私钥。",
		tools.StartHandler, contracts.StartInput{}, contracts.StartOutput{})

	register(srv, rt, "ssh_exec",
		"在指定会话内执行命令。超时是正常结果（timed_out=true）；本地超时只关闭通道，"+
			"远端进程可能仍在运行，需要杀掉远端进程请传 enforce_timeout=true。",
		tools.ExecHandler, contracts.ExecInput{}, contracts.ExecOutput{})

	register(srv, rt, "ssh_close",
		"关闭一个会话（session）或全部活动会话（all=true）。已关闭的会话会保留为可查询的历史记录。",
		tools.CloseHandler, contracts.CloseInput{}, contracts.CloseOutput{})

	register(srv, rt, "ssh_list",
		"列出会话及其状态、cwd、执行次数与空闲时长。include_closed=true 可包含已关闭会话的历史记录。",
		tools.ListHandler, contracts.ListInput{}, contracts.ListOutput{})

	register(srv, rt, "ssh_hosts",
		"列出 ~/.ssh/config 里配置的主机别名及其解析出的地址、用户、端口与私钥路径。"+
			"可用 query 做关键字过滤。纯查询，不建立连接。",
		tools.HostsHandler, contracts.HostsInput{}, contracts.HostsOutput{})

	register(srv, rt, "ssh_install",
		"构建 SSH 免密登录：生成密钥对、把公钥分发到目标机并验证。"+
			"host 也可以填 ~/.ssh/config 里的 Host 别名。"+
			"不接受 password 参数；请用一次性环境变量 SSH_MCP_BOOTSTRAP_PASSWORD，或按返回的 manual_command 人工执行。",
		tools.InstallHandler, contracts.InstallInput{}, contracts.InstallOutput{})

	return srv, nil
}

// register 是唯一调用 mcp.AddTool 的地方，把纯业务 Handler 包成 SDK Handler。
func register[In any, Out any](
	srv *sdk.Server,
	rt *tools.Runtime,
	name, desc string,
	h tools.Handler[In, Out],
	in In,
	out Out,
) {
	sdk.AddTool(srv, &sdk.Tool{Name: name, Description: desc},
		func(ctx context.Context, req *sdk.CallToolRequest, input In) (*sdk.CallToolResult, Out, error) {
			o, err := h(ctx, rt, input)
			if err != nil {
				// SDK 会把普通 error 转成 IsError=true 的工具结果，
				// 并把 err.Error() 放入文本块。错误三要素
				// （code / message / hint / detail）都在 err 文本里。
				return nil, o, err
			}
			// SDK 依据强类型 Out 自动填充 StructuredContent，
			// 并在 Content 为空时补一个 JSON 文本块。
			return nil, o, nil
		})
}

// DescribeError 把任意错误渲染为带三要素的业务错误。
// 供框架层与测试断言复用。
func DescribeError(err error) *mcperrors.Error {
	return mcperrors.From(err)
}
