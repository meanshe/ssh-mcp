# ssh-mcp

基于会话的 SSH MCP Server。Go 实现，编译为单文件静态二进制，可直接 scp 到局域网板卡运行。

- 17 个工具：会话生命周期 `ssh_start` / `ssh_exec` / `ssh_close` / `ssh_list` / `ssh_hosts` / `ssh_install`；远程开发 `ssh_kill` / `ssh_ls` / `ssh_cat` / `ssh_write` / `ssh_grep` / `ssh_glob` / `ssh_mkdir` / `ssh_delete` / `ssh_move` / `ssh_sync` / `ssh_push`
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

构建入口只有根目录两个脚本，产物统一输出到根目录 `dist/`：

```bash
./build.sh           # all：vet + test + 当前平台二进制 + 全平台分发包
./build.sh dev       # 只构建当前平台二进制
./build.sh deploy    # 全平台交叉编译 + 分发包 + .sha256 + 自动安装当前平台包
./build.sh clean     # 删除 dist/

build.cmd dev        # Windows 用此入口，指令与 build.sh 一致
```

`deploy` 末尾会自动安装当前平台包：Windows 装到 `D:\workbench\apps\ssh-mcp`，
Linux 装到 `/opt/ssh-mcp`；安装时先 `cd` 到安装根再解包，只覆盖 `bin/`、`etc/`、
`man/`、`lib/`、`includes/`，`var/` 下的用户数据保留。可用
`INSTALL_ROOT=<路径>` 改目标，`INSTALL=0` 关闭自动安装。

分发包命名：`<产品>-<版本><阶段>-<OS>-<架构>[-<语言标签>].<扩展名>`。

- 阶段：`STAGE=alpha|beta|rc|final`（默认 `final`，正式版无标记）、`STAGE_NUM=1..n`
- 语言：默认不带标记即表示默认中文；非中文构建设 `LOCALE=en_US` 等 CLDR 下划线形式，`zh_Hans_CN` 可区分简繁
- 示例：`ssh-mcp-1.0.0-linux-amd64.tar.gz`（正式版，默认中文）、`ssh-mcp-1.0.0-rc2-linux-amd64-en_US.tar.gz`（候选版）

`-` 切顶层字段，`_` 只在语言字段内切 language/script/REGION，便于动态解析。包内目录为
`bin/`、`etc/ssh_mcp/`、`man/`、`lib/`、`includes/`、`var/logs/`，
可执行文件固定为 `bin/ssh-mcp`（Windows 为 `bin/ssh-mcp.exe`），
每个归档旁附同名 `.sha256` 文件。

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
