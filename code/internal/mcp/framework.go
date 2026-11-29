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

// New 装配 MCP Server：注册 17 个工具并设置统一错误边界。
//
// 工具分两组：
//   - 会话生命周期（6 个）：ssh_start / ssh_exec / ssh_close / ssh_list /
//     ssh_hosts / ssh_install；
//   - 远程开发能力（11 个）：ssh_kill / ssh_ls / ssh_cat / ssh_write /
//     ssh_grep / ssh_glob / ssh_mkdir / ssh_delete / ssh_move / ssh_sync /
//     ssh_push。
//
// 这是本项目唯一 import MCP SDK 的文件。internal/tools/ 下的纯业务
// handler 与 internal/session/ 完全不依赖 SDK，SDK 代际变化只影响这里。
func New(rt *tools.Runtime) (*sdk.Server, error) {
	srv := sdk.NewServer(&sdk.Implementation{
		Name:    ServerName,
		Version: ServerVersion,
	}, nil)

	// ---- 会话生命周期 -----------------------------------------------------
	register(srv, rt, "ssh_start",
		"创建或复用 SSH 会话。同一 name 的会话会被复用，断线后同名调用可重建连接并保留 cwd/env。"+
			"host 可以填 IP，也可以填 ~/.ssh/config 里的 Host 别名（如 dev），会自动解析成实际地址、用户、端口与私钥。",
		tools.StartHandler, contracts.StartInput{}, contracts.StartOutput{})

	register(srv, rt, "ssh_exec",
		"在指定会话内执行命令。默认 120s 本地等待预算：timeoutMs 可放宽或显式传 0 禁用上限（只受 ctx 约束）。"+
			"超时或按停止键取消时关闭通道，并向远端进程组发 SIGHUP；killed=true 表示信号已送达。"+
			"超时是正常结果（timed_out=true），不是工具错误。",
		tools.ExecHandler, contracts.ExecInput{}, contracts.ExecOutput{})

	register(srv, rt, "ssh_close",
		"关闭一个会话（session）或全部活动会话（all=true）。关闭前尽力向远端进程组发 SIGHUP。"+
			"已关闭的会话会保留为可查询的历史记录。",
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

	// ---- 远程开发能力 -----------------------------------------------------
	register(srv, rt, "ssh_kill",
		"强制关闭池化 SSH 会话，并在关闭前尽力向远端进程组发 SIGHUP（挂起命令的兜底恢复）。",
		tools.KillHandler, contracts.KillInput{}, contracts.KillOutput{})

	register(srv, rt, "ssh_ls",
		"列举远端目录。支持 all（含隐藏项）、recursive（递归）与 max_entries 上限。",
		tools.LsHandler, contracts.LsInput{}, contracts.LsOutput{})

	register(srv, rt, "ssh_cat",
		"读取远端文件，内容走 stdout 原始字节流；max_bytes 限制读取量，超限返回 truncated=true。",
		tools.CatHandler, contracts.CatInput{}, contracts.CatOutput{})

	register(srv, rt, "ssh_write",
		"写入远端文件。内容经 stdin 流式传输，不受命令长度限制；append=true 追加，make_dirs=true 自动建父目录。",
		tools.WriteHandler, contracts.WriteInput{}, contracts.WriteOutput{})

	register(srv, rt, "ssh_grep",
		"搜索远端文件内容，支持正则/字面量、忽略大小写与 max_matches 上限；单文件也会打印文件名。",
		tools.GrepHandler, contracts.GrepInput{}, contracts.GrepOutput{})

	register(srv, rt, "ssh_glob",
		"按 glob 模式查找远端文件，支持 * / ? / ** 跨层级匹配与 max_matches 上限。",
		tools.GlobHandler, contracts.GlobInput{}, contracts.GlobOutput{})

	register(srv, rt, "ssh_mkdir",
		"创建远端目录。parents=true 时递归创建缺失的父目录，否则只创建最后一级。",
		tools.MkdirHandler, contracts.MkdirInput{}, contracts.MkdirOutput{})

	register(srv, rt, "ssh_delete",
		"删除远端文件或目录。删除目录需 recurse=true；force=true 时路径不存在不报错。",
		tools.DeleteHandler, contracts.DeleteInput{}, contracts.DeleteOutput{})

	register(srv, rt, "ssh_move",
		"在远端移动或重命名文件/目录。overwrite=true 时允许覆盖已存在的目标。",
		tools.MoveHandler, contracts.MoveInput{}, contracts.MoveOutput{})

	register(srv, rt, "ssh_sync",
		"远端同步到本地镜像（整树）：可用 paths / exclude 收窄，体积超限整体拒绝，镜像独有文件默认不删（delete=true 才删）。",
		tools.SyncHandler, contracts.SyncInput{}, contracts.SyncOutput{})

	register(srv, rt, "ssh_push",
		"本地镜像推回远端：自动排除插件自有的 .remote-ssh.json 与占位 README.md，支持 paths / exclude 收窄与体积预检。",
		tools.PushHandler, contracts.PushInput{}, contracts.PushOutput{})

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
