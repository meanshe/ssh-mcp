# ssh-mcp

基于会话的 SSH MCP Server。Go 实现，编译为单文件静态二进制，可直接 scp 到局域网板卡运行。

- 工具：`ssh_start` / `ssh_exec` / `ssh_close` / `ssh_list` / `ssh_hosts` / `ssh_install`
- 支持 `~/.ssh/config` 主机别名：`host` 参数直接填 `dev` 这类别名
- 多会话状态完全隔离，支持复用、空闲回收、断线重建、超时控制
- 传输：stdio（默认，由 MCP 客户端拉起）/ Streamable HTTP（常驻进程，token 鉴权）

📖 **完整文档**：[`code/README.md`](code/README.md) —— 安装、配置、CLI、工具表、故障速查
📋 **技术规范**：[`docs/spec.md`](docs/spec.md) —— 接口定义、核心逻辑、错误码、验收清单

## 目录结构

```
├── docs/spec.md      # 技术规范（唯一事实来源）
├── code/              # Go 实现
│   ├── cmd/ssh-mcp/   # 生产入口（cobra 命令树）
│   ├── cmd/devcheck/  # 真机验收工具（业务层 + 协议层）
│   ├── internal/      # cli / config / contracts / logx / mcp / mcperrors / session / sshconfig / sshx / tools / version
│   └── tests/         # 单元 + 集成 + 真实 stdio 子进程 + stdout 纯净测试
└── LICENSE
```

## 快速开始

```bash
cd code
make build     # -> bin/ssh-mcp
make dist      # -> dist/ 多架构静态二进制
make check     # vet + test
```

## 命令行

```bash
ssh-mcp version                              # 查看版本号
ssh-mcp token                                # 生成 MCP 访问 token
ssh-mcp serve                                # stdio 传输（默认）
ssh-mcp serve --http --addr 0.0.0.0:8080    # HTTP 常驻，token 鉴权
ssh-mcp serve --http --daemon --pid-file /var/run/ssh-mcp.pid
ssh-mcp stop --pid-file /var/run/ssh-mcp.pid --wait 10s
```

不带子命令时默认等价于 `ssh-mcp serve`，兼容直接把它配成 MCP 客户端子进程的用法。
