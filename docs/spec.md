# ssh-mcp 设计规格（spec.md）

| 项    | 值                                                        |
| ---- | -------------------------------------------------------- |
| 项目   | `ssh-mcp`（工作区 `E:/meanshe/ssh-mcp`）                      |
| 版本   | v1.0.0（正式版，Go 实现已落地并通过真机验收）                             |
| 日期   | 2026-12-16                                               |
| 状态   | **已实现**：本文定义接口与行为，实现代码位于 `code/`，已通过单元测试、集成测试与 dev 真机联调  |
| 运行形态 | Go 静态二进制 `ssh-mcp`，MCP **stdio**（客户端管道拉起）或 **Streamable HTTP**（双击/常驻）传输，无运行时依赖 |
| 参考基线 | `Z:/arm-toolkit-mcp/src/arm_debug_mcp`（目录结构 / 命名 / 实现风格） |
| 交付位置 | 代码 `code/`，规范 `docs/spec.md`                             |

> 📌 **v0.2.0 修订**：技术路线由 TypeScript/npm 整体迁移为 **Go 静态二进制**。  
> 起因是目标环境为局域网内的板卡类设备，不方便安装 `npx` / `uv` / `python`。  
> 业务契约（工具名、状态机、隔离模型、错误码、超时矩阵）**完全不变**，  
> 变化的是运行时形态、SSH 实现库、MCP 框架与构建交付方式。

> 📌 **v0.3.0 修订**：新增 **SSH config 主机别名** 能力与第 6 个工具 `ssh_hosts`。
>
> - 新增 `internal/sshconfig` 包：解析 `~/.ssh/config`，把 `Host dev` 这类别名解析成实际地址 / 用户 / 端口 / 私钥。
> - `ssh_start` / `ssh_install` 的 `host` 参数现在**可以填别名**，无需记 IP。
> - 新增 `ssh_hosts` 工具：纯查询，列出配置里的别名及其解析结果。
> - 新增 `HostKeyAlias` 参数支持，透传到 known_hosts 记录键。
> - 详细语义见 §5.8 与 D9。

> 📌 **v0.5.0 修订**：工具集由 6 个扩展为 **17 个**，新增完整远程开发能力。
>
> - 新增 11 个工具：`ssh_kill`、`ssh_ls`、`ssh_cat`、`ssh_write`、`ssh_grep`、
>   `ssh_glob`、`ssh_mkdir`、`ssh_delete`、`ssh_move`、`ssh_sync`、`ssh_push`。
> - `ssh_exec` 本地等待预算默认 120 秒；`timeoutMs` 可放宽，显式 `0` 禁用上限。
>   超时或取消时向远端进程组发 `SIGHUP`，并通过 PID + PGID + starttime + boot_id
>   四元身份校验防止陈旧 PID 文件误杀复用进程。
> - `ssh_sync` / `ssh_push` 提供本地镜像双向同步，体积超限整体拒绝；镜像独有文件默认不删。
> - 文件工具不依赖 SFTP，shell 脚本兼容 dash / ash / bash。
> - 详细语义见 §11 与 `code/README.md` 工具表。

> 📌 **v0.4.0 修订**：新增 **cobra 命令行** 与 **HTTP 常驻传输**。
>
> - `internal/cli` 包提供命令树：`version` / `token` / `serve` / `stop`。
> - 新增 `internal/version` 包作为版本号的**单一来源**，避免 CLI 与 MCP 协议层版本漂移。
> - 新增 **Streamable HTTP** 传输，进程常驻，用 **Bearer token** 鉴权。
> - 新增 **daemon** 模式（`serve --http --daemon`）与 `stop` 子命令，支持跨平台进程管理。
> - 详细语义见 §7.7 与 D10。

---

## 0. 结论先行

本规格交付 **17 个工具**（6 个会话生命周期 + 11 个远程开发）、**1 个会话存储**、**1 个 SSH 传输抽象**、**1 个 SSH config 别名解析器**、**1 套统一错误语义**，可直接按本文编码。  
**MCP 层全部交给官方成熟框架**：不自建注册表、不自建 JSON-RPC 调度、不自建 schema/协议/传输层（见 D3）。

> 🟢 **实施状态（v1.0.0 正式版）**：本文描述的 Go 实现已全部落地，
> 通过 `go build` / `go vet` / `go test` / `go test -race` 全量回归，
> 并在 **dev 主机（`172.16.40.125`，用户 `pi`）**
> 上完成业务层与协议层双层真机验收。
> 剩余待办集中在交叉编译产物实机验证与老旧 sshd 兼容验证。

| #  | 关键决策     | 采纳方案                                                                       | 一句话理由                                           |
| -- | -------- | -------------------------------------------------------------------------- | ----------------------------------------------- |
| D1 | SSH 传输   | `golang.org/x/crypto/ssh`，**每会话一个独立 `*ssh.Client`**                        | 纯 Go 零外部依赖，单文件二进制可跑在老旧 Ubuntu/ARM 板卡上           |
| D2 | 会话状态     | 每次 `ssh_exec` 独立 channel + 会话内**显式维护** `cwd`/`env`；不用长驻交互式 shell           | 无提示符/转义/串台问题，状态可查询可复现                           |
| D3 | MCP 框架   | **官方 Go SDK** `github.com/modelcontextprotocol/go-sdk v1.8.0` 泛型 `AddTool` | 协议组织官方维护；框架负责注册/校验/schema/传输/生命周期，业务层零协议代码      |
| D4 | 查询能力     | 增设 `ssh_list`（对应参考项目 `arm_session_list`）                                   | 「查询」无独立工具则无法满足；可按需裁剪                            |
| D5 | Host key | 默认 `accept-new` + 自有指纹库；不匹配**绝不自动覆盖**                                      | 防 MITM；`x/crypto/ssh` 原生支持 `knownhosts` 解析与指纹比对 |
| D6 | 免密登录密码   | 密码**不进工具参数**；只允许一次性环境变量 `SSH_MCP_BOOTSTRAP_PASSWORD`，否则返回人工命令              | 密码不进 LLM 上下文、不落盘、不进日志                           |
| D7 | 密钥类型     | 默认 `ed25519`，**必须允许显式降级为 `rsa`（3072）**                                     | OpenSSH 7.2（Ubuntu 16.04）不支持 ed25519，老设备必须能降级   |
| D8 | 老旧设备兼容   | 显式保留 `ssh-rsa` / `diffie-hellman-group14-sha1` / `hmac-sha1` 回退通道          | 目标板卡 sshd 版本不可控，兼容能力要能开可关                       |
| D9 | 主机寻址     | 解析 `~/.ssh/config`，`host` 参数可直接填 `Host` 别名；新增 `ssh_hosts` 查询别名             | 运维已有别名体系，重复维护 IP 清单是负担与出错源                      |
| D10 | 命令行与常驻   | `cobra` 命令树 + **stdio / Streamable HTTP 双传输**；HTTP 用 Bearer token 鉴权；支持 daemon 化 | 板卡无运行时依赖，需要一条命令查版本、生成凭据、常驻对外提供服务            |

> ⚠️ 六个待拍板点见 §12；默认按上表实现，不阻塞编码。  
> 📌 **v0.1.x 废弃项**：自建 `ToolRegistry` / `protocol.ts` / `server.ts` / `stdio.ts` 全部作废；  
> `ssh2` → `x/crypto/ssh`；Zod v4 → Go struct + `jsonschema` tag。

---

## 1. 目标与非目标

### 1.1 目标

- [ ] **G1** 会话创建、查询、复用、关闭、超时回收、断线清理，全生命周期可观测。
- [ ] **G2** 多会话状态隔离：连接、`cwd`、`env`、执行序列、输出缓冲、超时控制器互不共享。
- [ ] **G3** `ssh_start` / `ssh_exec` / `ssh_close` / `ssh_install` 四个主工具 + `ssh_list` / `ssh_hosts` 两个查询工具。
- [ ] **G4** `ssh_install` 构建免密登录：密钥生成、公钥分发、幂等、验证、密码零落地。
- [ ] **G5** 接口定义、核心逻辑、调用入口、错误处理四件事在本文全部定死，实现阶段不再做设计选择。
- [ ] **G6** 目录结构、命名、注释语气、`describe()` / 「文本块 + 结构化结果」风格与 `arm_debug_mcp` 同构。
- [ ] **G7** MCP 协议层零自研：工具注册、参数校验、schema 生成、stdio 帧、生命周期、关闭钩子全部由官方 Go SDK 提供。
- [ ] **G8** 产物为**单文件静态二进制**（`CGO_ENABLED=0`），可直接 scp 到目标板卡运行，**目标机无需任何运行时依赖**。
- [ ] **G9** 兼容老旧 sshd（OpenSSH 7.2 / Ubuntu 16.04）与 ARM 板卡架构。
- [ ] **G10** 复用运维既有的 `~/.ssh/config` 主机别名：`host` 参数填别名即可建会话，`ssh_hosts` 可列出别名清单。
- [x] **G11** 提供命令行入口：一条命令查版本号、生成 MCP 访问 token、启动常驻服务、停止常驻服务。

### 1.2 非目标

- 不做交互式终端仿真（`vim`/`top` 等全屏程序）、不转发 PTY。
- 不做文件传输（scp/sftp 工具），本期只在 `ssh_install` 内部使用一次 exec 写 `authorized_keys`。
- 不做命令白名单 / 命令审计判决（参考项目的 `arm_exec` 白名单是板端取证约束，本工具是通用 SSH 通道）。
- 不做 Streamable HTTP 传输（参考项目是 daemon，本项目是 stdio 单进程）。
  → **v0.4.0 已实现**，见 §7.7.4（stdio 仍是默认，HTTP 是可选的常驻模式）。
- 不实现 `ControlMasterTransport`，只保留 `Transport` 接口扩展点。
- **不自研** MCP 协议层 / JSON-RPC 调度 / JSON Schema helper / stdio 帧编解码（由官方 SDK 提供）。
- 不做多目标机并发编排（单次只操作一台；多台请起多个会话）。

---

## 2. 参考基线与风格映射

### 2.1 模块映射（Python → Go）

| `arm_debug_mcp`     | `code/internal/`                                    | 职责                                  | 自研?           |
| ------------------- | --------------------------------------------------- | ----------------------------------- | ------------- |
| `__main__.py`       | `cmd/ssh-mcp/main.go`                               | 进程入口：框架装配、信号与退出清理                   | 薄装配           |
| `stdio_mode.py`     | SDK `mcp.StdioTransport`                            | stdio 帧编解码与 stdout 独占               | **零实现**       |
| `server.py`         | SDK `mcp.Server` + `internal/mcp/framework.go`      | 工具注册、调度、协议版本、生命周期                   | **零实现** + 装配  |
| `protocol.py`       | SDK `mcp.AddTool` + `internal/mcp/types.go`         | schema 推断、`CallToolResult` 构造       | **零实现** + 薄封装 |
| `config.py`         | `internal/config/config.go`                         | 配置加载（env > config.env > 默认值）        | 自研            |
| `session.py`        | `internal/session/session.go`                       | `SessionStore` + 状态机 + reaper       | 自研（核心）        |
| `ssh.py`            | `internal/sshx/transport.go`                        | `Transport` 接口 + `XcryptoTransport` | 自研（核心）        |
| `board.py`          | `internal/session/session.go`                       | 会话级门面（合并，避免过度分层）                    | 自研            |
| `tools/__init__.py` | `internal/mcp/framework.go`（注册段）                    | `mcp.AddTool` 调用集中在 framework       | 薄装配           |
| `tools/exec.py` 等   | `internal/tools/{start,exec,close,list,install}.go` | 每工具一个纯业务 handler                    | 自研（业务）        |
| `config/config.env` | `config/config.env.example`                         | 配置样例                                | 文档            |
| （无对应）           | `internal/cli/*.go`                                 | cobra 命令树：version / token / serve / stop | 自研（v0.4.0）   |
| （无对应）           | `internal/version/version.go`                       | 版本号单一来源（编译期注入）                    | 自研（v0.4.0）   |

> 参考项目是 **Python + 标准库、离线 Ubuntu** 环境，必须自己实现 `protocol.py`；本项目是  
> **Go 单文件二进制**场景，同等功能由官方 SDK 提供，因此「零实现」列是刻意的设计选择，  
> 不是省略。自研代码集中在 SSH 会话与传输这两块真正的项目价值上。

### 2.2 继承的命名与约定

- 工具名前缀 `ssh_`，参数用 **snake_case**——`session`、`identity_file`、`timeout_s`、`on_exists`。
- 参数契约用 **Go struct + `json` tag** 定义，由 SDK 自动推断 `inputSchema` / `outputSchema`；  
  字段说明用 `jsonschema:"..."` tag；**不手写 schema helper**。
- Go 内部标识符用 **camelCase**，JSON 边界字段用 **snake_case**（靠 `json` tag 显式映射）。
- 会话 ID：`ssh-<12hex>`；会话名校验沿用 `NAME_RE = ^[A-Za-z0-9][A-Za-z0-9_.\-]{0,63}$`。
- 结果对象沿用 `CommandResult{RC, Stdout, Stderr, OK}`，扩展 `TimedOut / Truncated / DurationMs`。
- 每个会话/传输提供 `Describe() SessionInfo`，字段用 snake_case，含 `state`、`last_error`、`idle_s`。
- 错误类型带 `Code + Message + Hint + Detail`，参考 `SshError` / `ToolError`。
- 每个工具返回 SDK 的 **`*mcp.CallToolResult`**；业务层返回强类型 `Out`，由 SDK 填充  
  `StructuredContent` 并补 JSON 文本块（**业务层不手填 `StructuredContent`**，见 §8.2）。
- 工具层只回事实，不做归因（参考 `AGENTS.md` 的「服务端不诊断」）。
- 日志一律 stderr，stdout 只写协议帧；注释说明「为什么」而非「是什么」。
- **框架接触面唯一**：只有 `internal/mcp/framework.go` 与 `cmd/ssh-mcp/main.go` 导入 SDK；  
  `internal/tools/` 与 `internal/session/` 不 import SDK 包（便于切换 SDK 代际，见 §7.5）。
- **包名避开标准库冲突**：SSH 传输包命名为 `internal/sshx`（不是 `ssh`），避免与  
  `golang.org/x/crypto/ssh` 在同一文件里 import 时产生歧义。

---

## 3. 架构与目录结构

```
┌─────────────────────────────────────────────────────────────────┐
│  MCP Client (WorkBuddy / Claude Desktop)  ── stdio ──           │
├─────────────────────────────────────────────────────────────────┤
│  github.com/modelcontextprotocol/go-sdk v1.8.0  —— 官方，零自研   │
│   mcp.Server · mcp.StdioTransport · mcp.AddTool[In,Out]          │
│   自动提供：schema 推断 / 参数校验 / 协议版本 / 调度 / 生命周期     │
│                              │                                  │
│  cmd/ssh-mcp/main.go → internal/mcp/framework.go                │
│                        (只做装配：注册 6 个工具 + 退出钩子)          │
├─────────────────────────────┼───────────────────────────────────┤
│  ┌───────────────────────────▼───────────────────────────────┐  │
│  │ internal/tools/: start.go exec.go close.go list.go install.go│ │
│  │ 每个导出 Handler[In,Out](ctx, runtime, In) (Out, error)    │ │
│  └───────────────────────────┬───────────────────────────────┘  │
│              ┌────────────────┴─────────────────┐               │
│       internal/session (SessionStore)  internal/config          │
│       SshSession × N                       internal/mcperrors   │
│         │ 1 : 1                                                  │
│       internal/sshx (XcryptoTransport, 每会话独立 *ssh.Client)     │
│         │                                                       │
│       internal/install (密钥对 / authorized_keys / 验证)            │
└─────────────────────────────┬───────────────────────────────────┘
                              │ TCP/22
                    远端 Linux 主机 / ARM 板卡
```

### 3.1 目录树

```
E:/meanshe/ssh-mcp/
├── README.md                      # 项目入口说明
├── build.sh                      # 统一构建入口（all/dev/deploy/clean）
├── build.cmd                     # Windows 构建入口，指令与 build.sh 一致
├── dist/                         # 统一产物目录（二进制 + packages/）
├── docs/
│   └── spec.md                   # 本文
├── code/
│   ├── go.mod                    # module github.com/meanshe/ssh-mcp
│   ├── go.sum
│   ├── .mcp.json.example         # MCP 客户端接入示例（stdio）
│   ├── .mcp.json.http.example    # MCP 客户端接入示例（Streamable HTTP）
│   ├── README.md                 # 使用文档（CLI / 工具表 / 配置 / 故障速查）
│   ├── config/
│   │   └── config.env.example    # 配置项示例
│   ├── cmd/
│   │   ├── ssh-mcp/
│   │   │   └── main.go           # 进程入口：cobra 命令树 + 装配 + 信号处理
│   │   └── devcheck/             # 真机验收工具（非生产产物）
│   │       ├── main.go           # 业务层端到端验收（直接调 Handler）
│   │       └── mcpcheck/main.go  # 协议层验收（真实子进程 + 真实 stdio 帧）
│   ├── internal/
│   │   ├── version/
│   │   │   └── version.go        # 版本号单一来源（编译期 ldflags 注入）
│   │   ├── cli/
│   │   │   ├── root.go           # cobra 根命令树 + 装配函数 + 信号 context
│   │   │   ├── version.go        # version 子命令
│   │   │   ├── token.go          # token 生成 / 读写 / 轮换 / 恒定时间比对
│   │   │   ├── token_cmd.go      # token 子命令
│   │   │   ├── serve_cmd.go      # serve 子命令（stdio / HTTP / daemon）
│   │   │   ├── stop_cmd.go       # stop 子命令
│   │   │   ├── daemon_unix.go    # 后台脱离：Setsid（!windows）
│   │   │   ├── daemon_windows.go # 后台脱离：CREATE_NEW_PROCESS_GROUP \| CREATE_BREAKAWAY_FROM_JOB（windows）
│   │   │   ├── stop_unix.go      # SIGTERM 终止 + 信号 0 探活（!windows）
│   │   │   ├── stop_windows.go   # taskkill 终止 + Win32 OpenProcess/GetExitCodeProcess 探活（windows）
│   │   │   └── cli_test.go       # CLI / token / HTTP 鉴权 / daemon 测试
│   │   ├── config/
│   │   │   └── config.go         # 配置加载与优先级
│   │   ├── mcperrors/
│   │   │   └── errors.go         # 错误码体系 + Error（code/message/hint/detail）
│   │   ├── install/
│   │   │   └── install.go        # 密钥生成 / 公钥分发 / 验证
│   │   ├── contracts/
│   │   │   └── types.go          # 6 个工具的 In/Out struct（集中定义）
│   │   ├── mcp/
│   │   │   └── framework.go      # 唯一框架接触面：注册 6 个工具 + 错误边界
│   │   ├── session/
│   │   │   └── session.go        # 核心：SessionStore / 状态机 / reaper
│   │   ├── sshconfig/
│   │   │   └── sshconfig.go      # SSH config 别名解析（v0.3.0 新增）
│   │   ├── sshx/
│   │   │   ├── transport.go      # 核心：Transport 接口 + XcryptoTransport
│   │   │   ├── known_hosts.go    # Host key 策略（accept-new / strict / off）
│   │   │   └── algo.go           # 老旧 sshd 算法兼容矩阵
│   │   ├── logx/
│   │   │   └── log.go            # stderr 结构化日志（stdout 永不写）
│   │   └── tools/
│   │       ├── tools.go          # 共享工具层：命令包装 / 引用 / cwd 处理
│   │       ├── resolve.go        # 别名解析适配层（v0.3.0 新增）
│   │       ├── start.go          # 纯业务 Handler[In,Out]，不 import SDK
│   │       ├── exec.go
│   │       ├── close.go
│   │       ├── list.go
│   │       ├── hosts.go          # ssh_hosts（v0.3.0 新增）
│   │       └── install.go
│   └── tests/
│       ├── integration_test.go   # 进程内 InMemory 传输端到端
│       ├── session_test.go       # 会话生命周期集成测试
│       ├── regression_test.go    # 历史缺陷回归
│       ├── sshconfig_test.go     # 别名端到端（v0.3.0 新增）
│       ├── stdio_test.go         # 真实子进程 stdio 握手回归（v0.3.0 新增）
│       ├── stdout_purity_test.go # stdout 纯净性回归（v0.4.0 新增）
│       └── mockssh_test.go       # 本地 mock SSH 服务端
└── LICENSE
```



### 3.2 分层约束

| 层                                                   | 允许                                       | 禁止                                       |
| --------------------------------------------------- | ---------------------------------------- | ---------------------------------------- |
| **MCP SDK**（外部依赖）                                   | 工具注册、参数校验、schema 生成、调度、stdio 帧、协议版本、生命周期 | 知道 SSH 的存在                               |
| `cmd/ssh-mcp/main.go` / `internal/mcp/framework.go` | 装配框架、注册 6 个工具、错误包装、退出钩子                  | 承载业务逻辑                                   |
| `internal/mcp/types.go`                             | In/Out struct 定义、json/jsonschema tag     | 业务逻辑                                     |
| `internal/tools/`                                   | 参数语义、调 `SessionStore`、渲染事实               | 直接持有 `*ssh.Client`、**import SDK 包**、诊断根因 |
| `internal/session/`                                 | 生命周期、隔离、超时、reaper                        | 知道 MCP / JSON-RPC                        |
| `internal/sshx/`                                    | 连接、channel、字节流、断线事件                      | 知道会话名、cwd 语义                             |
| `internal/install/`                                 | 密钥与 authorized_keys                      | 读取非本工具产生的私钥以外凭据                          |

---

## 4. 关键设计决策（备选 → 优缺点 → 采纳）

### D1 · SSH 传输实现

| 方案                                | 优点                      | 缺点                                  | 结论       |
| --------------------------------- | ----------------------- | ----------------------------------- | -------- |
| `golang.org/x/crypto/ssh`         | 纯 Go、零 cgo、静态二进制、可控算法列表 | 不支持 ControlMaster 复用、需自己管 keepalive | ✅ **采纳** |
| `mark3labs/mcp-go` + `ssh2` 类库    | 生态成熟                    | ssh 库多为 cgo 或进程外依赖，交叉编译麻烦           | ❌        |
| 调用系统 `ssh` 命令（`-o ControlMaster`） | 与 OpenSSH 完全一致，老设备兼容最好  | Windows 无 `-S`；外部进程生命周期难管；密钥传参易泄漏   | ❌        |

**采纳 `x/crypto/ssh`**，理由：

1. **静态二进制**：`CGO_ENABLED=0` 交叉编译出 `linux/amd64`、`linux/arm64`、`linux/arm`，  
   直接 scp 到目标板卡，**目标机零依赖**——这正是选 Go 的根本目的。
2. **算法可控**：`ClientConfig` 可显式指定 `HostKeyAlgorithms` / `KeyExchanges` / `Ciphers` /  
   `MACs`，能精确对齐老旧 OpenSSH（见 D8）。
3. **每会话一个 `*ssh.Client`**：天然满足隔离要求，无需全局状态。

### D2 · 会话状态语义

沿用 v0.1.1：每次 `ssh_exec` 开一个独立 `ssh.Session`（channel），会话级状态（`cwd`/`env`）  
显式记录在 `SshSession` 上，**不依赖长驻交互 shell**。

理由：长驻 shell 需要处理提示符、转义、命令回显与串台，状态不可复现；显式状态可查询、可测试。

### D3 · MCP 开发框架（v0.2.0 按评审意见锁定）

**采纳官方 Go SDK**：`github.com/modelcontextprotocol/go-sdk v1.8.0`。

| 方案                                      | 结论       | 理由                                         |
| --------------------------------------- | -------- | ------------------------------------------ |
| **官方 `go-sdk`**（MCP 协议组织 + Google 团队维护） | ✅ **采纳** | 协议一致性有保障；泛型 API 简洁；支持 2026-07-28 modern 协议 |
| `mark3labs/mcp-go`（社区）                  | ❌        | 社区维护，与官方规范同步有延迟；API 风格更传统                  |
| `fastmcp`（Python 系移植）                   | ❌        | 非 Go 原生，抽象层过厚                              |
| 低阶 `mcp.Server.AddTool` + 手写 schema     | ❌        | 要自己维护 schema 与校验，等于自研协议层                   |

**框架契约（外部依赖，本项目不实现）**：

```go
// 注册：泛型 In/Out，schema 自动推断
mcp.AddTool(server, &mcp.Tool{
    Name:        "ssh_start",
    Description: "创建或复用 SSH 会话",
}, func(
    ctx context.Context,
    req *mcp.CallToolRequest,
    input StartInput,
) (*mcp.CallToolResult, StartOutput, error) {
    // 业务实现
    return nil, out, nil
})

// 运行：stdio 传输
server := mcp.NewServer(&mcp.Implementation{Name: "ssh-mcp", Version: "0.2.0"}, nil)
err := server.Run(ctx, &mcp.StdioTransport{})
```

**框架负责**：schema 推断与校验、`tools/list` / `tools/call` 调度、协议版本协商、  
stdio 帧编解码、连接生命周期、工具错误 → `IsError` 转换。

**已从源码实测确认的关键行为**（决定本项目实现方式）：

| # | 事实                                                                              | 对本项目的约束                                                                       |
| - | ------------------------------------------------------------------------------- | ----------------------------------------------------------------------------- |
| 1 | 推断出的 schema 带 `additionalProperties: false`                                     | 未声明字段在进 handler 前就被拒；`ssh_install` 的 `password` 必须**显式声明为字段**才能被业务层拦截（见 §5.6） |
| 2 | `jsonschema` tag **只当描述用，不支持 `default` tag**                                    | **所有默认值由业务层处理**；Go 零值 ≠ 业务默认值，必须用指针或独立 `Has*` 语义                              |
| 3 | `omitempty` / `omitzero` 决定字段是否进 `required`                                     | 可选参数一律带 `omitempty`；必填参数不带                                                    |
| 4 | 指针字段推断为 `["null","boolean"]` 一类的联合类型                                            | 用 `*bool` 表达「未传」与「显式 false」的差别                                                |
| 5 | handler 返回普通 `error` → SDK 自动包成 `IsError=true` 的工具结果                            | 业务层只 `return nil, out, err`，不手工构造错误结果                                         |
| 6 | 业务层自己填的 `StructuredContent` 会被 SDK **无条件覆盖**                                    | 输出**必须**用强类型 `Out`；禁止业务层手填 `StructuredContent`                                |
| 7 | `Out = any` 时不生成输出 Schema                                                       | 需要输出 Schema 时**必须**用具体 struct                                                 |
| 8 | 支持协议版本 `2026-07-28` / `2025-11-25` / `2025-06-18` / `2025-03-26` / `2024-11-05` | 可用 `ServerOptions.SupportedProtocolVersions` 收窄                               |
| 9 | `mcp.NewInMemoryTransports()` 可用                                                | 可做进程内端到端测试，不必拉起真实 stdio 子进程                                                   |

### D4 · 工具集

固定 6 个：`ssh_start` / `ssh_exec` / `ssh_close` / `ssh_list` / `ssh_hosts` / `ssh_install`。  
`ssh_list` 对应参考项目的 `arm_session_list`，是「会话查询」能力的唯一载体；  
`ssh_hosts` 是「主机清单查询」能力的唯一载体（v0.3.0 新增，见 D9）。

### D5 · Host key 策略

默认 `accept-new` + 自有指纹库（`~/.ssh/ssh_mcp_known_hosts`），**不匹配绝不自动覆盖**。

`x/crypto/ssh` 提供 `ssh/knownhosts` 包，可直接复用：

```go
kh, err := knownhosts.New(knownHostsFile)          // strict：未知主机报 KeyError
// accept-new：先查 knownhosts，查不到则记录并放行
```

实现要点：

- `accept-new`：主机 key 未在库中 → 写入库并放行；**已在库中但不一致 → 直接拒绝**（`HOST_KEY_REJECTED`）。
- `strict`：主机不在库中 → 直接拒绝（`HOST_KEY_UNSUPPORTED`）。
- `off`：`ssh.InsecureIgnoreHostKey()`，仅供内网调试，需在 hint 中显式警告。
- `knownhosts.KeyError` 里能取到「已知指纹」与「实际指纹」，一并返回给用户人工比对。

### D6 · 免密登录的密码边界

密码**不进工具参数**、不进 `Config`、不进日志、不进返回值、不进异常。  
只允许一次性环境变量 `SSH_MCP_BOOTSTRAP_PASSWORD`；无该变量时返回**人工命令**，  
由用户在自己终端执行一次（沿用参考项目 `AGENTS.md`「首次配对由人工完成」的硬约束）。

**Go 实现的额外约束**：`os.Getenv` 读到的密码是 `string`（不可擦除），  
因此：

- 用完立刻 `os.Unsetenv("SSH_MCP_BOOTSTRAP_PASSWORD")`，**不缓存到任何结构体字段**；
- 不把密码放进 `ssh.ClientConfig.Auth` 的长期持有对象之外的地方；
- 绝不 `fmt.Sprintf` 到任何日志或错误消息里；
- 认证失败时**不回显** sshd 的原始提示（OpenSSH 会回显 "Permission denied (publickey,password)"，  
  这条消息本身不含密码，安全；但若使用 `ssh.Password` 且服务端把密码回显则需过滤）。

### D7 · `ssh_install` 的密钥类型策略

| 场景                                  | 密钥类型                 | 原因                                         |
| ----------------------------------- | -------------------- | ------------------------------------------ |
| 默认（现代 sshd ≥ 6.5）                   | `ed25519`            | 短、快、安全；`x/crypto` 原生支持生成与 OpenSSH 格式序列化    |
| 老旧 sshd（OpenSSH < 6.5，Ubuntu 16.04） | **必须降级为 `rsa` 3072** | OpenSSH 7.2 之前的版本**不支持 ed25519** 主机密钥与用户密钥 |

因此 `ssh_install` 提供 `key_type` 参数（`ed25519` / `rsa`），默认 `ed25519`，  
并在返回的 `hints` 中说明「目标设备 sshd 版本较老时改用 `key_type=rsa`」。

### D8 · 老旧 sshd 算法兼容矩阵

`x/crypto/ssh` 的默认算法集对 OpenSSH 7.2 类设备基本可用，但需**可显式收窄/放开**：

| 类别     | `x/crypto` 默认                                                  | 本项目策略                                                        |
| ------ | -------------------------------------------------------------- | ------------------------------------------------------------ |
| 主机密钥   | `defaultHostKeyAlgos` 含 `ssh-rsa`（SHA-1）                       | 保留；`accept-new` 首次记录的是服务端实际提供的算法                             |
| 用户公钥签名 | `rsa-sha2-256` → `rsa-sha2-512` → `ssh-rsa`（SHA-1 回退）          | 保留全部；`x/crypto` 已显式处理 OpenSSH 7.2–7.7 的 `server-sig-algs` 兼容 |
| 密钥交换   | `defaultKexAlgos` 含 `diffie-hellman-group14-sha1`（insecure 标记） | 保留；老设备可能只支持该组                                                |
| 加密算法   | 默认不含 CBC（`aes128-ctr` 等）                                       | 若设备只支持 CBC，需显式放开 `aes128-cbc`（标记为 insecure）                  |
| MAC    | `defaultMACs` 含 `hmac-sha1`                                    | 保留                                                           |

**实现**：`internal/sshx/algo.go` 提供 `ApplyLegacyCompat(cfg *ssh.ClientConfig, legacy bool)`，  
当 `legacy=true` 时把 `ssh-rsa` / `diffie-hellman-group14-sha1` / `hmac-sha1` /  
`aes128-ctr` 显式写入列表；`legacy=false` 时使用 `x/crypto` 默认值。  
通过 `SSH_MCP_LEGACY_SSH=1` 或 `ssh_start { legacy_compat: true }` 开启。

> 依据：`x/crypto/ssh/common.go` 中 `defaultHostKeyAlgos` / `defaultKexAlgos` /  
> `defaultMACs` / `supportedCiphers` 的实际定义，以及 `client_auth.go` 中对  
> OpenSSH 7.2–7.7 RSA 签名回退的显式处理。

### D9 · SSH config 主机别名（v0.3.0）

**问题**：运维已经在 `~/.ssh/config` 里维护了主机别名（`Host dev` → `172.16.40.125`、  
用户 `pi`、私钥路径）。让工具再维护一份 IP 清单，等于双份真相，必然漂移。

**采纳**：新增 `internal/sshconfig` 包解析 OpenSSH config；`ssh_start` / `ssh_install`  
的 `host` 参数**既可以是 IP，也可以是别名**。解析不出别名时按字面量处理，行为不变。

**参数优先级**（本项目的显式约定，与 OpenSSH 的"命令行覆盖 config"一致）：

```text
调用方显式参数
  > ssh_config 中命中的 Host 别名
  > 全局运行配置默认值
```

| 字段             | `ssh_start` 继承 | `ssh_install` 继承 | 说明                                   |
| -------------- | -------------- | ---------------- | ------------------------------------ |
| `HostName`     | ✓              | ✓                | 别名 → 实际地址                            |
| `User`         | ✓              | ✓                |                                      |
| `Port`         | ✓              | ✓                |                                      |
| `IdentityFile` | ✓              | ✗                | **`ssh_install` 刻意不继承**：避免覆盖用户已装好的私钥 |
| `HostKeyAlias` | ✓              | ✗                | known_hosts 记录键                      |

**与 OpenSSH 的两处刻意差异**（安全优先，已在实现与测试中固定）：

1. **`Host *` 块里的 `HostName` 不套用到直填的 IP。**  
   OpenSSH 会把 `Host *` 的 `HostName` 套用到任意目标（包括直接填的 IP）。  
   本项目**不采纳**：否则用户填 `172.16.40.125` 可能被静默改道到另一个地址。  
   但 `Host *` 里的 `User` / `Port` / `IdentityFile` 照常继承。
2. **同一关键字的多余参数宽松处理。**  
   OpenSSH 遇到 `User a b` 会报 `keyword user extra arguments at end of line`；  
   本项目只取 `args[0]`，不报错。

其余语义（否定 pattern 否决整块、逐参数 first-wins、行尾注释规则、`Include` 递归等）  
与 OpenSSH 保持一致，并以 `ssh -G` 的实测输出为基准逐条校准，详见 §5.8。

---

## 5. 接口定义

### 5.1 `internal/session/types.go` — 公共类型

```go
package session

// State 会话状态机取值。
type State string

const (
    StateStarting State = "starting"
    StateReady    State = "ready"
    StateBusy     State = "busy"
    StateDead     State = "dead"
    StateClosing  State = "closing"
    StateClosed   State = "closed"
)

// Spec 一次会话的连接与策略参数。
type Spec struct {
    Name             string            // 复用键；空则自动生成
    Host             string
    Port             int
    User             string
    IdentityFile     string            // 私钥路径
    Cwd              string            // 初始工作目录
    Env              map[string]string // 会话级环境变量
    ConnectTimeout   time.Duration
    IdleTTL          time.Duration
    StrictHostKey    string            // accept-new | strict | off
    LegacyCompat     bool              // 老旧 sshd 算法兼容开关
}

// ConnectSpec 把会话参数投影成传输层需要的连接参数。
// 传输层不 import 本包，避免 session ↔ sshx 循环依赖。
func (s Spec) ConnectSpec() sshx.ConnectSpec {
    return sshx.ConnectSpec{
        Host:           s.Host,
        Port:           s.Port,
        User:           s.User,
        IdentityFile:   s.IdentityFile,
        ConnectTimeout: s.ConnectTimeout,
        StrictHostKey:  s.StrictHostKey,
        LegacyCompat:   s.LegacyCompat,
    }
}

// CommandResult 单次命令执行结果（= sshx.ExecResult 的别名，避免复制字段）。
type CommandResult = sshx.ExecResult

// Info 是 Describe() 返回的会话快照，字段名与 JSON 边界一致（snake_case）。
type Info struct {
    Session      string   `json:"session"`
    Name         string   `json:"name"`
    Target       string   `json:"target"`      // user@host:port
    State        State    `json:"state"`
    Transport    string   `json:"transport"`   // "x/crypto-ssh"
    Generation   int      `json:"generation"`  // 断线重建次数
    Cwd          string   `json:"cwd"`
    EnvKeys      []string `json:"env_keys"`    // 只给键名，不给值
    ExecCount    int      `json:"exec_count"`
    CreatedAt    int64    `json:"created_at"`  // epoch ms
    LastUsedAt   int64    `json:"last_used_at"`
    IdleS        int64    `json:"idle_s"`
    MasterAlive  bool     `json:"master_alive"`
    LastError    string   `json:"last_error"`
    Reused       bool     `json:"reused"`
}

// CloseReport 是关闭会话后的事实报告。
type CloseReport struct {
    Session          string   `json:"session"`
    Name             string   `json:"name"`
    Released         []string `json:"released"`           // 被中止的 in-flight 命令
    State            State    `json:"state"`
    Reason           string   `json:"reason"`
    InFlightAborted  int      `json:"in_flight_aborted"`
}
```


### 5.2 `internal/sshx/transport.go` — 传输接口

```go
package sshx

// ConnectSpec 描述一次 SSH 连接的参数。
// 定义在传输层而非 session 层：session 依赖 sshx，反向依赖会造成 import cycle。
type ConnectSpec struct {
    Host           string
    Port           int
    User           string
    IdentityFile   string
    ConnectTimeout time.Duration
    StrictHostKey  string // accept-new | strict | off
    LegacyCompat   bool
}

// ExecOptions 是一次执行的本地策略。
type ExecOptions struct {
    Timeout        time.Duration
    MaxOutputBytes int
    EnforceTimeout bool
}

// ExecResult 是单次命令执行的事实结果。
type ExecResult struct {
    RC         int
    Stdout     string
    Stderr     string
    OK         bool // RC == 0 && !TimedOut
    TimedOut   bool
    Truncated  bool
    DurationMs int64
}

// Transport 是一次物理 SSH 连接的抽象，与会话语义解耦。
type Transport interface {
    Namespace() string                              // = SessionID，一对一
    Connect(ctx context.Context, spec ConnectSpec) error
    Exec(ctx context.Context, command string, opts ExecOptions) (ExecResult, error)
    IsAlive() bool
    Describe() TransportInfo
    Close() error
    OnDisconnect(cb func(reason string))
}

// TransportInfo 是传输层的事实快照。
type TransportInfo struct {
    Transport   string `json:"transport"`
    Target      string `json:"target"`
    MasterAlive bool   `json:"master_alive"`
    LastError   string `json:"last_error"`
}

// CreateTransport 构造传输实例；namespace 与 SessionID 一一对应。
func CreateTransport(namespace string, cfg *config.Config) Transport
```

> **依赖方向（关键约束）**：`sshx` **不 import** `session`。连接参数与执行结果类型
> 一律定义在 `sshx` 侧，`session` 单向 import `sshx`，反向不成立。
> 会话层通过 `session.Spec.ConnectSpec()` 做一次投影即可，无需共享结构体。

**`Connect()` 固定行为**：

| 行为       | 实现                                                                                       |
| -------- | ---------------------------------------------------------------------------------------- |
| 只走密钥     | `Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}`；**不注册 password / keyboard-interactive** → 等价 `BatchMode=yes` |
| 不卡交互提示  | `ssh.ClientConfig.Timeout = spec.ConnectTimeout`；无 `AuthCallback` 交互提示                    |
| 指定密钥     | `ssh.ParsePrivateKey(readFile(spec.IdentityFile))`；缺失 → `INVALID_ARG` + 指向 `ssh_install`          |
| 保活       | 客户端侧 keepalive：`go` 定时发 `ssh.GlobalRequest("keepalive@openssh.com")`；服务端侧 `ServerAliveInterval` 不由客户端控制       |
| 主机校验     | `HostKeyCallback` 委托 `internal/sshx/known_hosts.go`                                    |
| 断线       | `client.Wait()` 返回或连接出错 → 触发 `OnDisconnect` 回调，携带原因字符串                          |
| 算法兼容     | `LegacyCompat=true` 时由 `algo.go` 显式扩展算法列表                                          |

**`Exec()` 契约**：

- 每次调用新建 `ssh.Session`（独立 channel），`session.StdoutPipe()` / `StderrPipe()` 读入**本次调用局部**缓冲。
- `session.Start(cmd)` 后并发 `session.Wait()`；`Wait()` 返回 `*ssh.ExitError` 时取 `ExitStatus()` 作为 RC。
- 本地超时：定时器触发 → `session.Close()`（关闭 channel）→ 返回 `RC=124, TimedOut=true`，
  stderr 追加 `ssh-mcp: command timed out after Ns`。
- 输出按字节累计，超 `MaxOutputBytes` 停止追加并置 `Truncated`（**不提前关流**，避免远端 SIGPIPE）。
- 任何 channel 级异常 → 包装为 `*mcperrors.Error`，附底层 `err.Error()` 原文。

### 5.3 `internal/session/session.go` — 会话与存储

```go
package session

// Session 是一个逻辑会话：持有连接 + cwd/env + 执行序列。
type Session struct {
    mu          sync.Mutex
    id          string
    spec        Spec
    state       State
    generation  int
    transport   sshx.Transport
    cwd         string
    env         map[string]string
    execCount   int
    createdAt   int64
    lastUsedAt  int64
    lastError   string
    closedAt    int64
    reused      bool

    execMu   sync.Mutex            // 同会话 exec 串行
    inFlight map[int64]context.CancelFunc // 本次执行的取消控制器
    nextCall int64
}

// Store 是会话仓库：active + history + singleflight。
type Store struct {
    mu      sync.RWMutex
    active  map[string]*Session
    history []*Session             // tombstone 环形队列
    pending map[string]*singleflightCall
    cfg     *config.Config
    kh      *sshx.KnownHostStore
}

// Store 的公开方法
func NewStore(cfg *config.Config, kh *sshx.KnownHostStore) *Store
func (s *Store) NewID() string                                  // ssh-<12hex>
func (s *Store) ValidateName(name string) (string, error)      // NAME_RE
func (s *Store) Resolve(ref string) *Session                   // id 或 name
func (s *Store) List(includeClosed bool) []Info
func (s *Store) Count() int                                     // 仅 active
func (s *Store) CanStart() bool
func (s *Store) AcquireOrCreate(ctx context.Context, spec Spec, onExists string) (*AcquireResult, error)
func (s *Store) Close(ctx context.Context, ref string, opts CloseOptions) (*CloseReport, error)
func (s *Store) CloseAll(ctx context.Context) error
func (s *Store) Reap(ctx context.Context) error
func (s *Store) StartReaper(ctx context.Context)                // time.Ticker
func (s *Store) Shutdown(ctx context.Context) error

// AcquireResult 描述一次 start 的结果事实。
type AcquireResult struct {
    Session   *Session
    Created   bool
    Reused    bool
    Rebuilt   bool // 断线重建：沿用 id/name/cwd/env，只换物理连接
}

// CloseOptions 控制关闭行为。
type CloseOptions struct {
    Force  bool
    Reason string
}
```

`singleflightCall` 是同 key 的合并单元：

```go
type singleflightCall struct {
    done   chan struct{}
    result *AcquireResult
    err    error
}
```

### 5.4 `internal/mcperrors/errors.go` — 错误码体系

> **包名**：原定 `internal/errors` 与标准库 `errors` 同名，import 时必然歧义
> （`errors.New` vs `errors.Error`）。改名为 **`internal/mcperrors`**，
> 包名 `mcperrors`，业务代码统一写 `mcperrors.New(...)`。

```go
package mcperrors

// Code 是本项目全部业务错误码。
type Code string

const (
    CodeInvalidArg         Code = "INVALID_ARG"
    CodeSessionNotFound    Code = "SESSION_NOT_FOUND"
    CodeSessionClosed      Code = "SESSION_CLOSED"
    CodeSessionDead        Code = "SESSION_DEAD"
    CodeSessionExists      Code = "SESSION_EXISTS"
    CodeSessionBusy        Code = "SESSION_BUSY"
    CodeSessionLimit       Code = "SESSION_LIMIT"
    CodeConnectTimeout     Code = "CONNECT_TIMEOUT"
    CodeAuthFailed         Code = "AUTH_FAILED"
    CodeHostKeyRejected    Code = "HOST_KEY_REJECTED"
    CodeHostKeyUnsupported Code = "HOST_KEY_UNSUPPORTED"
    CodeConnectionRefused  Code = "CONNECTION_REFUSED"
    CodeDNSFailure         Code = "DNS_FAILURE"
    CodeExecTimeout        Code = "EXEC_TIMEOUT"
    CodeCwdUnavailable     Code = "CWD_UNAVAILABLE"
    CodeTransportLost      Code = "TRANSPORT_LOST"
    CodeKeygenFailed       Code = "KEYGEN_FAILED"
    CodeInstallFailed      Code = "INSTALL_FAILED"
    CodeInternal           Code = "INTERNAL"
)

// Error 是业务错误：带码、带可操作提示、带底层原文。
type Error struct {
    Code    Code
    Message string
    Hint    string
    Detail  string // 底层原文，截断 512 字节
    Session string
}

// Error 文本的三要素格式：code / message / hint / detail。
// §8.2 规定错误文本必须含全部三要素，故此格式为唯一渲染出口。
func (e *Error) Error() string {
    var b strings.Builder
    b.WriteString(string(e.Code))
    b.WriteString(": ")
    b.WriteString(e.Message)
    if e.Hint != "" {
        b.WriteString("\n提示：")
        b.WriteString(e.Hint)
    }
    if e.Detail != "" {
        b.WriteString("\n原始错误：")
        b.WriteString(e.Detail)
    }
    return b.String()
}

// New 构造业务错误。
func New(code Code, message, hint string) *Error
// WithDetail 附加底层原文（自动截断）。
func (e *Error) WithDetail(detail string) *Error
// WithSession 附加会话名。
func (e *Error) WithSession(s string) *Error
```

> **导入约定**：`mcperrors` 需 `import "strings"`（渲染 `Error()` 用 `strings.Builder`）。
> 业务代码若同时需要标准库 `errors`，两者可共存：
> `mcperrors "github.com/meanshe/ssh-mcp/internal/mcperrors"` + 标准库 `"errors"`，
> **不产生歧义**（这正是改名而非保留 `errors` 包名的原因）。

**框架交互**：`internal/mcp/framework.go` 的错误边界把 `*mcperrors.Error` 转成
`return nil, out, err`（SDK 自动包成 `IsError=true` 的工具结果，见 D3 事实 #5）；
未知异常 → `CodeInternal`，完整堆栈只写 stderr，**不回传客户端**。

### 5.5 `internal/config/config.go` — 配置

```go
package config

// Config 是全部运行期配置。
type Config struct {
    DefaultUser       string        // SSH_MCP_DEFAULT_USER，默认当前 OS 用户名
    DefaultPort       int           // 22
    IdentityFile      string        // ~/.ssh/id_ed25519_ssh_mcp
    KnownHostsFile    string        // ~/.ssh/ssh_mcp_known_hosts
    SSHConfigFile     string        // ~/.ssh/config，用于解析主机别名
    ConnectTimeout    time.Duration // 15s
    ExecTimeout       time.Duration // 60s
    SessionTTL        time.Duration // 30m   空闲上限
    MaxLifetime       time.Duration // 4h    绝对上限
    MaxSessions       int           // 16
    ReaperInterval    time.Duration // 15s
    MaxOutputBytes    int           // 1048576
    KeepaliveInterval time.Duration // 15s
    KeepaliveCountMax int           // 3
    ReconnectAttempts int           // 1
    CloseGrace        time.Duration // 2s
    StrictHostKey     string        // accept-new | strict | off
    LegacyCompat      bool          // 老旧 sshd 算法兼容
    LogLevel          string        // debug | info | warn | error
    HistorySize       int           // 20，closed/dead tombstone 保留条数
    DefaultKeyType    string        // ed25519 | rsa
    BootstrapPassword string        // 一次性读取项，用后立即 Unsetenv，不进 redact()

    // BootstrapPasswordEnv 是读取一次性引导密码的环境变量名。
    BootstrapPasswordEnv string
}

// Load 按 env > config.env > 默认值 的优先级加载配置。
func Load(path string) (*Config, error)

// Redact 返回可安全写日志的配置快照。
func (c *Config) Redact() map[string]any
```

**默认值常量**（与 v0.1.1 一致）：

| 键                       | 环境变量                            | 默认值                |
| ----------------------- | ------------------------------- | ------------------ |
| `DefaultUser`           | `SSH_MCP_DEFAULT_USER`            | 当前 OS 用户名          |
| `DefaultPort`           | `SSH_MCP_DEFAULT_PORT`            | 22                 |
| `IdentityFile`          | `SSH_MCP_IDENTITY_FILE`           | `~/.ssh/id_ed25519_ssh_mcp` |
| `KnownHostsFile`        | `SSH_MCP_KNOWN_HOSTS_FILE`        | `~/.ssh/ssh_mcp_known_hosts` |
| `SSHConfigFile`         | `SSH_MCP_SSH_CONFIG_FILE`         | `~/.ssh/config`    |
| `ConnectTimeout`        | `SSH_MCP_CONNECT_TIMEOUT_S`       | 15                |
| `ExecTimeout`           | `SSH_MCP_EXEC_TIMEOUT_S`          | 60                |
| `SessionTTL`            | `SSH_MCP_SESSION_TTL_S`           | 1800              |
| `MaxLifetime`           | `SSH_MCP_MAX_LIFETIME_S`          | 14400             |
| `MaxSessions`           | `SSH_MCP_MAX_SESSIONS`            | 16                |
| `ReaperInterval`        | `SSH_MCP_REAPER_INTERVAL_S`       | 15                |
| `MaxOutputBytes`        | `SSH_MCP_MAX_OUTPUT_BYTES`        | 1048576           |
| `KeepaliveInterval`     | `SSH_MCP_KEEPALIVE_INTERVAL_S`    | 15                |
| `KeepaliveCountMax`     | `SSH_MCP_KEEPALIVE_COUNT_MAX`     | 3                 |
| `ReconnectAttempts`     | `SSH_MCP_RECONNECT_ATTEMPTS`      | 1                 |
| `CloseGrace`            | `SSH_MCP_CLOSE_GRACE_MS`          | 2000              |
| `StrictHostKey`         | `SSH_MCP_STRICT_HOST_KEY`         | `accept-new`      |
| `LegacyCompat`          | `SSH_MCP_LEGACY_SSH`              | `false`           |
| `LogLevel`              | `SSH_MCP_LOG_LEVEL`               | `info`            |
| `HistorySize`           | `SSH_MCP_HISTORY_SIZE`            | 20                |
| `DefaultKeyType`        | `SSH_MCP_DEFAULT_KEY_TYPE`        | `ed25519`         |
| `BootstrapPassword`     | `SSH_MCP_BOOTSTRAP_PASSWORD`      | 无（一次性，用后 unset）    |

优先级与参考项目 `config.py` 一致：`os.Getenv` > `config/config.env` > 内置默认；键名大写下划线。
`config.env` 为 shell 风格 `KEY="value"`，支持 `#` 注释与 `${VAR}` 展开。

`SSHConfigFile` 的路径在加载后会做 `~` 展开（`config.ExpandHome`），
与 `IdentityFile` / `KnownHostsFile` 一致。


### 5.6 `internal/mcp/types.go` — 工具参数契约

> **本章是 6 个工具的唯一事实来源。**
> `In` struct 由 SDK 自动推断为 `inputSchema`；`Out` struct 由 SDK 自动推断为 `outputSchema`，
> 并自动填入 `StructuredContent` 与 JSON 文本块（业务层**不手填** `StructuredContent`，见 D3 事实 #6）。
>
> **默认值一律由业务层处理**：`jsonschema` tag 不支持 `default`（D3 事实 #2），
> Go 零值（`0` / `""` / `nil` / `false`）不等于业务默认值。
> 对「未传」与「显式传零值」有区别的字段，用 **指针类型**（`*bool` / `*int`）表达。

#### `ssh_start` — 创建或复用会话

```go
type StartInput struct {
    Host            string            `json:"host" jsonschema:"目标主机 IP 或主机名；也可填 ~/.ssh/config 里的 Host 别名（如 dev），会自动解析为实际地址、用户、端口与私钥，必填"`
    User            string            `json:"user,omitempty" jsonschema:"登录用户名，默认取配置中的默认用户"`
    Port            int               `json:"port,omitempty" jsonschema:"SSH 端口，1-65535，默认 22"`
    Name            string            `json:"name,omitempty" jsonschema:"会话名，复用键之一；字母数字开头，可含 _ . -，最长 64 字符"`
    IdentityFile    string            `json:"identity_file,omitempty" jsonschema:"私钥路径，支持 ~ 展开；默认取配置"`
    Cwd             string            `json:"cwd,omitempty" jsonschema:"初始工作目录，默认 ~"`
    Env             map[string]string `json:"env,omitempty" jsonschema:"会话级环境变量，键须为合法标识符"`
    ConnectTimeoutS int               `json:"connect_timeout_s,omitempty" jsonschema:"连接超时秒数，默认 15"`
    IdleTTLS        int               `json:"idle_ttl_s,omitempty" jsonschema:"该会话空闲回收秒数，默认 1800"`
    OnExists        string            `json:"on_exists,omitempty" jsonschema:"同名会话已存在时的行为：reuse / error / replace，默认 reuse"`
    StrictHostKey   string            `json:"strict_host_key,omitempty" jsonschema:"主机密钥校验策略：accept-new / strict / off，默认 accept-new"`
    LegacyCompat    bool              `json:"legacy_compat,omitempty" jsonschema:"是否启用老旧 sshd 算法兼容（ssh-rsa / dh-group14-sha1 / hmac-sha1）"`
}
```

| 参数 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `host` | string | ✓ | — | IP / 主机名 **或 `~/.ssh/config` 里的 Host 别名** |
| `user` | string | | `cfg.DefaultUser` | |
| `port` | integer | | 22 | 1–65535 |
| `name` | string | | 自动生成 | 复用键之一，受 `NAME_RE` 约束 |
| `identity_file` | string | | `cfg.IdentityFile` | 私钥路径，支持 `~` |
| `cwd` | string | | `~` | 初始工作目录 |
| `env` | object\<string\> | | `{}` | 会话级环境变量，键须匹配标识符正则 |
| `connect_timeout_s` | integer | | 15 | |
| `idle_ttl_s` | integer | | 1800 | 覆盖全局空闲上限 |
| `on_exists` | enum | | `reuse` | `reuse` / `error` / `replace` |
| `strict_host_key` | enum | | `cfg.StrictHostKey` | `accept-new` / `strict` / `off` |
| `legacy_compat` | boolean | | `false` | 见 D8 |

```go
type StartOutput struct {
    OK           bool     `json:"ok"`
    Session      string   `json:"session"`
    Name         string   `json:"name"`
    Target       string   `json:"target"`
    State        string   `json:"state"`
    Created      bool     `json:"created"`
    Reused       bool     `json:"reused"`
    Rebuilt      bool     `json:"rebuilt"`
    Generation   int      `json:"generation"`
    Cwd          string   `json:"cwd"`
    EnvKeys      []string `json:"env_keys,omitempty"`
    Alias        string   `json:"alias,omitempty"`
    ResolvedFrom string   `json:"resolved_from,omitempty"`
    Code         string   `json:"code,omitempty"`
    Message      string   `json:"message,omitempty"`
    Hint         string   `json:"hint,omitempty"`
}
```

`rebuilt=true` 表示沿用了原 id/name/cwd/env、只更换了物理连接。

- `alias`：命中的 `~/.ssh/config` 别名；直接填 IP 时为空。
- `resolved_from`：别名解析的可读说明，形如 `主机别名 "dev" → pi@172.16.40.125:22`。
- `env_keys`：会话级环境变量的键列表（**只回显键名，不回显值**）。

> 实现说明：`idle_ttl_s` 与传输类型**不**出现在输出里。
> 空闲回收上限属于会话内部状态，由 `ssh_list` 的会话快照体现；
> 传输实现固定为 `x/crypto-ssh`，作为实现细节不外泄给调用方。

#### `ssh_exec` — 在会话内执行

```go
type ExecInput struct {
    Session       string            `json:"session" jsonschema:"会话 id 或名称，必填"`
    Command       string            `json:"command" jsonschema:"要在远端执行的 shell 片段，必填"`
    Cwd           string            `json:"cwd,omitempty" jsonschema:"本次执行的工作目录，默认沿用会话当前目录"`
    Env           map[string]string `json:"env,omitempty" jsonschema:"本次追加或覆盖的环境变量，默认不写回会话"`
    TimeoutS      int               `json:"timeout_s,omitempty" jsonschema:"本地执行超时秒数，默认 60"`
    MaxOutputBytes int              `json:"max_output_bytes,omitempty" jsonschema:"单次输出字节上限，超出截断，默认 1048576"`
    EnforceTimeout bool             `json:"enforce_timeout,omitempty" jsonschema:"是否用远端 timeout 命令包裹以真正终止远端进程"`
    Root          bool              `json:"root,omitempty" jsonschema:"是否前置 sudo -n 执行；注意 sudo 默认重置环境变量"`
    PersistCwd    *bool             `json:"persist_cwd,omitempty" jsonschema:"成功后是否把 cwd 写回会话状态，默认 true"`
}
```

| 参数 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `session` | string | ✓ | — | 会话 id 或 name |
| `command` | string | ✓ | — | 远端 shell 片段（原样执行） |
| `cwd` | string | | 会话 cwd | 本次目录；`persist_cwd=true` 时成功后写回 |
| `env` | object\<string\> | | `{}` | 本次追加/覆盖，默认**不写回**会话 |
| `timeout_s` | integer | | 60 | |
| `max_output_bytes` | integer | | `cfg.MaxOutputBytes` | |
| `enforce_timeout` | boolean | | false | 用远端 `timeout` 包裹，见 §6.3 |
| `root` | boolean | | false | 命令前置 `sudo -n `（env 不保证透传） |
| `persist_cwd` | boolean | | true | 成功后把 `cwd` 写回会话状态；用 `*bool` 区分「未传」与「显式 false」 |

```go
type ExecOutput struct {
    OK          bool   `json:"ok"`
    Session     string `json:"session"`
    RC          int    `json:"rc"`
    Command     string `json:"command"`
    Stdout      string `json:"stdout"`
    Stderr      string `json:"stderr"`
    StdoutBytes int    `json:"stdout_bytes"`
    StderrBytes int    `json:"stderr_bytes"`
    DurationMs  int64  `json:"duration_ms"`
    TimedOut    bool   `json:"timed_out"`
    Truncated   bool   `json:"truncated"`
    Cwd         string `json:"cwd"`
    Code        string `json:"code,omitempty"` // 仅失败时出现，如 EXEC_TIMEOUT
    Message     string `json:"message,omitempty"`
    Hint        string `json:"hint,omitempty"`
}
```

超时是**正常工具结果**（`isError=false`），仅在 `code: 'EXEC_TIMEOUT'` 与 `timed_out: true` 中体现，
便于调用方按事实自行处置。

文本块格式（对齐 `tools/exec.py`）：

```
rc: 0
command: <实际下发命令>
session: ssh-1a2b3c4d5e6f   cwd: /home/pi

--- stdout ---
...
--- stderr ---
...
```

#### `ssh_close` — 关闭会话

```go
type CloseInput struct {
    Session string `json:"session,omitempty" jsonschema:"会话 id 或名称；与 all 二选一"`
    All     bool   `json:"all,omitempty" jsonschema:"是否关闭全部活动会话"`
    Force   bool   `json:"force,omitempty" jsonschema:"是否跳过关闭宽限期立即中止在途命令"`
}

type CloseOutput struct {
    OK            bool         `json:"ok"`
    Closed        []CloseReport `json:"closed"`
    AlreadyClosed []string     `json:"already_closed"`
    NotFound      []string     `json:"not_found"`
    Code          string       `json:"code,omitempty"`
    Message       string       `json:"message,omitempty"`
    Hint          string       `json:"hint,omitempty"`
}
```

#### `ssh_list` — 查询会话

```go
type ListInput struct {
    IncludeClosed bool `json:"include_closed,omitempty" jsonschema:"是否包含已关闭会话的历史记录"`
    Limit         int  `json:"limit,omitempty" jsonschema:"最多返回条数，默认 50"`
}

type ListOutput struct {
    OK             bool   `json:"ok"`
    Sessions       []Info `json:"sessions"`
    Total          int    `json:"total"`
    Active         int    `json:"active"`
    MaxSessions    int    `json:"max_sessions"`
    ReaperInterval int    `json:"reaper_interval_s"`
    Code           string `json:"code,omitempty"`
    Message        string `json:"message,omitempty"`
    Hint           string `json:"hint,omitempty"`
}
```

#### `ssh_hosts` — 查询 SSH config 主机别名（v0.3.0 新增）

```go
type HostsInput struct {
    Query string `json:"query,omitempty" jsonschema:"按别名过滤的关键字；为空则列出全部"`
}

type HostsOutput struct {
    OK      bool         `json:"ok"`
    Hosts   []HostsEntry `json:"hosts"`
    Total   int          `json:"total"`
    Config  string       `json:"config"`
    Code    string       `json:"code,omitempty"`
    Message string       `json:"message,omitempty"`
    Hint    string       `json:"hint,omitempty"`
}

type HostsEntry struct {
    Alias        string `json:"alias"`
    HostName     string `json:"host_name"`
    User         string `json:"user"`
    Port         int    `json:"port"`
    IdentityFile string `json:"identity_file"`
    HostKeyAlias string `json:"host_key_alias"`
    Source       string `json:"source"`
}
```

`ssh_hosts` 是**纯查询**：不建立任何连接、不读私钥、不写文件。
`config` 字段回显实际使用的 ssh config 路径（便于确认读的是哪个文件）。
`port` 为 0 表示 config 里没有声明端口，使用默认 22。

`query` 只对**别名**做大小写不敏感的子串匹配（`strings.Contains`），
不匹配地址或用户名 —— 与其说是「模糊搜索」，不如说是「别名过滤」，
以保证「查 dev 只返回 dev 系列别名」这类预期稳定可预测。

`source` 标明该条目来自哪个配置文件（`Include` 展开后会指向实际文件），
用于排查「为什么这台机器的配置没生效」。

#### `ssh_install` — 构建免密登录

```go
type InstallInput struct {
    Host      string `json:"host" jsonschema:"目标主机 IP 或主机名；也可填 ~/.ssh/config 里的 Host 别名，必填"`
    User      string `json:"user,omitempty" jsonschema:"登录用户名，默认取配置中的默认用户"`
    Port      int    `json:"port,omitempty" jsonschema:"SSH 端口，默认 22"`
    KeyPath   string `json:"key_path,omitempty" jsonschema:"密钥对存放路径，默认取配置"`
    KeyType   string `json:"key_type,omitempty" jsonschema:"密钥类型：ed25519 或 rsa；目标 sshd 版本较老时用 rsa，默认 ed25519"`
    Force     bool   `json:"force,omitempty" jsonschema:"是否覆盖已存在的密钥对；覆盖会作废旧公钥，慎用"`
    VerifyOnly bool  `json:"verify_only,omitempty" jsonschema:"只验证当前密钥是否已可用，不生成也不写远端"`

    // Password 显式声明为废弃字段：SDK 推断的 schema 默认 additionalProperties=false，
    // 若不声明，框架会在进入 handler 前直接拒绝整个调用（见 D3 事实 #1）。
    // 声明后由业务层给出明确提示，而不是一个含义不明的 schema 校验错误。
    Password string `json:"password,omitempty" jsonschema:"已废弃：请改用环境变量 SSH_MCP_BOOTSTRAP_PASSWORD，或按返回的 manual_command 人工执行一次"`
}
```

> `ssh_install` **不接受 `password` 参数**。字段存在仅为给出可操作的提示；
> 业务层收到非空 `password` → `INVALID_ARG`，提示改用环境变量或人工命令。

```go
type InstallOutput struct {
    OK                bool     `json:"ok"`
    KeyPath           string   `json:"key_path"`
    PublicKey         string   `json:"public_key"`
    FingerprintSHA256 string   `json:"fingerprint_sha256"`
    Installed         bool     `json:"installed"`
    Verified          bool     `json:"verified"`
    Method            string   `json:"method"` // already | auto | manual_required
    ManualCommand     string   `json:"manual_command,omitempty"`
    NextAction        string   `json:"next_action,omitempty"`
    Hints             []string `json:"hints,omitempty"`
    Code              string   `json:"code,omitempty"`
    Message           string   `json:"message,omitempty"`
    Hint              string   `json:"hint,omitempty"`
}
```

### 5.7 `internal/tools/` — 工具层形状

```go
package tools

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

// 6 个工具各自导出一个纯业务 Handler，不 import SDK：
var (
    StartHandler   Handler[contracts.StartInput,  contracts.StartOutput]
    ExecHandler    Handler[contracts.ExecInput,   contracts.ExecOutput]
    CloseHandler   Handler[contracts.CloseInput,  contracts.CloseOutput]
    ListHandler    Handler[contracts.ListInput,   contracts.ListOutput]
    HostsHandler   Handler[contracts.HostsInput,  contracts.HostsOutput]
    InstallHandler Handler[contracts.InstallInput, contracts.InstallOutput]
)
```

> **契约类型单独成包**：`internal/contracts/types.go` 只放 struct 定义与 tag，
> 不 import MCP SDK —— 因此 `internal/tools/` 与 `internal/mcp/` 都能依赖它，
> 而两者之间不会形成循环依赖。`internal/mcp` 这个包名只保留**框架装配**职责。
>
> **注册位置的最终裁定**：工具注册**全部集中在 `internal/mcp/framework.go`**。
> `internal/tools/` **不 import SDK**，只提供纯业务函数；
> `framework.go` 把它们包成闭包后交给 `sdk.AddTool`。
> 因此**不存在** `internal/tools/register.go`（该文件已在目录树中移除）。
>
> 这样切分的好处：`tools` 层可被普通 `testing` 直接调用测试，不依赖 SDK；
> SDK 代际变化只影响 `framework.go` 一个文件（见 §7.6）。

`internal/mcp/framework.go` 的注册形态：

```go
package mcp

// New 装配 Server：注册 6 个工具、设置错误边界。
func New(rt *tools.Runtime) (*sdk.Server, error) {
    srv := sdk.NewServer(&sdk.Implementation{
        Name:    ServerName,   // "ssh-mcp"
        Version: ServerVersion, // "0.2.0"
    }, nil)

    // 泛型包装：把纯业务 Handler 包成 SDK Handler
    register(srv, rt, "ssh_start",   "创建或复用 SSH 会话…", tools.StartHandler,   contracts.StartInput{},  contracts.StartOutput{})
    register(srv, rt, "ssh_exec",    "在会话内执行命令…",   tools.ExecHandler,    contracts.ExecInput{},   contracts.ExecOutput{})
    register(srv, rt, "ssh_close",   "关闭会话…",           tools.CloseHandler,   contracts.CloseInput{},  contracts.CloseOutput{})
    register(srv, rt, "ssh_list",    "列出会话…",           tools.ListHandler,    contracts.ListInput{},   contracts.ListOutput{})
    register(srv, rt, "ssh_hosts",   "列出主机别名…",       tools.HostsHandler,   contracts.HostsInput{},  contracts.HostsOutput{})
    register(srv, rt, "ssh_install", "构建 SSH 免密登录…",  tools.InstallHandler, contracts.InstallInput{}, contracts.InstallOutput{})

    return srv, nil
}

// register 是唯一调用 sdk.AddTool 的地方。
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
                return nil, o, err   // SDK 包成 IsError=true；错误三要素进 err 文本
            }
            return nil, o, nil        // SDK 自动填 StructuredContent
        })
}
```

> 上例中的 `sdk.` 前缀代表 `github.com/modelcontextprotocol/go-sdk/mcp` 的导入别名
> （避免与本包 `internal/mcp` 同名）。`contracts.` 前缀指**本项目**的
> `internal/contracts/types.go` 类型定义。两套命名在同一文件中并存，
> 因此统一使用 `sdk` 别名消歧。

### 5.8 `internal/sshconfig/` — SSH config 主机别名解析

> 本节是 `ssh_start` / `ssh_install` / `ssh_hosts` 三个工具的**别名语义唯一事实来源**。

#### 5.8.1 支持的关键字

只解析本项目实际会用到的关键字，其余关键字**静默忽略**（不报错、不猜测）：

| 关键字 | 语义 | 采纳场景 |
|---|---|---|
| `Host` | 块起始，其后是 pattern 列表 | 必需 |
| `HostName` | 别名对应的实际地址 | `ssh_start` 采纳（仅字面量块） |
| `User` | 登录用户名 | `ssh_start` / `ssh_install` 均继承 |
| `Port` | SSH 端口 | `ssh_start` / `ssh_install` 均继承 |
| `IdentityFile` | 私钥路径 | **仅 `ssh_start` 继承** |
| `HostKeyAlias` | known_hosts 记录键别名 | `ssh_start` 继承 |
| `Include` | 展开其他配置文件 | 支持，glob 无匹配不报错 |

#### 5.8.2 语义模型

```go
// Entry 是一个 Host 别名的解析结果。
type Entry struct {
    Alias        string // 命中的别名
    HostName     string // 实际地址
    User         string
    Port         int
    IdentityFile string
    HostKeyAlias string
    Source       string // 来源文件路径
    Line         int    // 来源行号

    // Matched 表示是否有任意块命中（含通配块）。
    Matched bool
    // Literal 表示是否有字面量（非通配）正向 pattern 命中。
    Literal bool
    // HostNameLiteral 表示 HostName 是否来自「明确声明目标」的块。
    HostNameLiteral bool
}
```

```go
// Lookup 返回 alias 的解析结果。
// ok 为 true 表示「该名称被配置明确声明过」；
// 纯 `Host *` 或隐含全局块命中时 ok == false，但仍会带回可继承的参数。
func (c *Config) Lookup(alias string) (*Entry, bool)

// List 返回所有明确声明过的别名，按声明顺序。
func (c *Config) List() []Entry
```

#### 5.8.3 与 OpenSSH 一致的部分

- 主机名与 pattern **大小写不敏感**；pattern 支持 `*` 与 `?` 通配。
- **first-wins 是逐参数的**：每个关键字取首个命中的块里的值。
- 首个 `Host` 之前的参数等价于 `Host *`，对未知主机也生效。
- 否定 pattern（`!foo`）是**否决整块**，不是「反向赋值」。
- 行尾注释规则：值后面「空格 + `#`」开始注释；`ro#ot`（`#` 前无空格）属于值本身；
  双引号内 `#` 保留。
- `Include` 的 glob 无匹配、字面文件不存在，都**不报错**。

#### 5.8.4 与 OpenSSH **刻意不同**的两处

| 场景 | OpenSSH | 本项目 | 理由 |
|---|---|---|---|
| `Host *` 块里的 `HostName` | 套用到任意主机 | **不采纳** | 避免「填 IP 直连被静默改道到别的主机」这类危险隐式行为 |
| 同一关键字多余参数 | 报错 | 宽松，取 `args[0]` | 本项目是查询/辅助工具，不因配置文件笔误让整次调用失败 |

`User` / `Port` / `IdentityFile` 仍然从 `Host *` 与全局块正常继承 ——
这与 OpenSSH 的取值优先级一致，只有「改写连接目标」这一件事被收紧。

#### 5.8.5 参数优先级

```text
调用方显式参数
  > ssh_config 中命中的 Host 别名
  > 全局运行配置默认值
```

`ssh_install` 的继承面**窄于** `ssh_start`：

| 参数 | `ssh_start` | `ssh_install` |
|---|---|---|
| `HostName` | ✓ | ✓ |
| `User` | ✓ | ✓ |
| `Port` | ✓ | ✓ |
| `IdentityFile` | ✓ | **✗** |

`ssh_install` 不继承 `IdentityFile`，因为它自己管密钥对的位置；
继承别名里的私钥路径会导致「用别名里的旧私钥去生成/覆盖新密钥对」。

#### 5.8.6 配置来源

```go
// Load 解析 ssh config 文件；文件不存在返回空配置而不是错误。
func Load(path string) (*Config, error)
```

- 路径来自 `SSH_MCP_SSH_CONFIG_FILE`，默认 `~/.ssh/config`。
- 加载失败**不阻断启动**：`internal/tools.Runtime.SSHConfig` 置为 `nil`，
  此时 `host` 参数按字面 IP / 主机名处理，`ssh_hosts` 返回 0 条且 `ok=true`。
  这保证「没有 ssh config 也能正常用 IP 连设备」这条主路径不被拖累。

---

## 6. 核心逻辑

### 6.1 会话状态机

```
ssh_start / AcquireOrCreate
   │
   ▼
starting ──connect ok──▶ ready ◀──── exec 结束 ────── busy
   │                       │  ▲                        │  ▲
   │ connect fail          │  └────── exec 开始 ───────┘  │
   ▼                       │                              │
(不入库，抛错并释放资源)     │ 断线 / keepalive 丢失         │ 断线
                           ▼                              │
                         dead ◀───────────────────────────┘
                           │
             ┌─────────────┴────────────────┐
             │ reconnect / ssh_start 同名复用 │──▶ ready (generation++)
             └─────────────┬────────────────┘
                           │ 放弃 / ssh_close / reaper / shutdown
                           ▼
                    closing ──▶ closed  (tombstone：可查询、不可复用)
```

| 迁移 | 触发 | 动作 |
|---|---|---|
| `→ starting` | `ssh_start` | 生成 id、singleflight 占位 |
| `starting → ready` | `Connect()` 成功 | 入库、`touch()` |
| `starting → (抛错)` | 连接失败 | 不入库、清占位、`transport.Close()` |
| `ready ↔ busy` | `ssh_exec` 起止 | `execMu` 串行、`touch()` |
| `ready/busy → dead` | `OnDisconnect` | 中止 in-flight、记 `lastError`、保留记录 |
| `dead → ready` | 重建 / 自动重连 | `generation++`，保留 `cwd`/`env`/`name`/`id` |
| 任意 active → closing → closed | `ssh_close` / reaper / shutdown | 见 §6.4 |

### 6.2 `ssh_start`：复用判定与并发防重

```
key = spec.Name != "" ? spec.Name : fmt.Sprintf("%s@%s:%d", user, host, port)

if call, ok := pending[key]; ok { return await(call) }   // singleflight 合并

call = &singleflightCall{done: make(chan struct{})}
pending[key] = call
defer delete(pending, key)

result, err := doAcquire(spec, onExists)
call.result, call.err = result, err
close(call.done)
```

`doAcquire` 内部逻辑：

```
found := Resolve(key)
if found != nil && found.State in {ready, busy} {
    switch onExists {
    case "error":   return nil, SESSION_EXISTS
    case "replace": Close(found.ID, {Force: true}); goto create
    default:        found.touch(); found.reused = true
                    return {Session: found, Created: false, Reused: true}
    }
}
if found != nil && found.State in {dead, closed} {
    // 断线重建：保留 id/name/cwd/env/execCount，只换 transport
    found.transport = sshx.CreateTransport(found.ID, cfg)
    if err := found.transport.Connect(ctx, found.spec.ConnectSpec()); err != nil {
        found.state = dead; found.lastError = err.Error()
        return nil, wrap(err)
    }
    found.generation++; found.state = ready; found.lastError = ""
    return {Session: found, Created: false, Reused: true, Rebuilt: true}
}
if !CanStart() { return nil, SESSION_LIMIT }

s := newSession(spec)
if err := s.transport.Connect(ctx, spec.ConnectSpec()); err != nil {
    s.transport.Close()          // 失败不占额度
    return nil, wrap(err)
}
active[s.ID] = s
return {Session: s, Created: true}
```

**复用时必须校验连接存活**：`transport.IsAlive() == false` 时按 `dead` 分支重建，
绝不把死连接当活连接返回。

### 6.3 `ssh_exec`：命令包装

`buildCommand()` 生成的远端脚本（远端为 Linux `/bin/sh`）：

```sh
cd '/home/pi' || { echo 'ssh-mcp: cwd unavailable' >&2; exit 250; }
export FOO='bar baz'
<command 原样>
```

- `shellQuote(s)`：`'` → `'\''`，整串再包单引号；`cwd` / `env` 值全部转义，防注入。
- **`cwd` 的 tilde 展开必须特殊处理**：单引号会阻止 shell 做 tilde 展开，
  `cd '~'` 会把字面 `~` 当目录名并失败（`bash: cd: ~: 没有那个文件或目录`）。
  会话默认 cwd 就是 `~`，因此 `cwd` 走独立的 `quoteCwd()`：
  - `~` / `~/` → `"$HOME"`
  - `~/rest` → `"$HOME"/'rest'`
  - 其余路径 → 单引号包裹（防注入）

  这条规则已在真机（`dev` 主机）上验证过，不是理论推断。
- `env` 键须匹配 `^[A-Za-z_][A-Za-z0-9_]*$`，否则 `INVALID_ARG`（不可拼进 `export`）。
- `cd` 失败 → RC `250` → 映射 `CWD_UNAVAILABLE`，`hint` 指向 `cwd` 参数。
- `root=true` → 用户命令前置 `sudo -n `；文档标注：sudo 默认重置环境，`env` 不保证透传。
- `enforce_timeout=true` → 整段包成 `timeout -k 2s <n>s sh -c <quoted>`；
  依赖远端 `timeout`（GNU coreutils / busybox）。找不到时返回 RC 127 + 原始 stderr，
  **不自动降级、不替调用方判断**。

> `cwd` 由 `ssh_exec` 的 `cwd` 参数**显式维护**，不从命令输出里解析 `pwd`。
> `persist_cwd=true`（默认）且执行成功后，把本次 `cwd` 写回会话状态。

执行流程：

```
s := store.Resolve(args.Session)
if s == nil { return SESSION_NOT_FOUND }
if s.State in {closed, closing} { return SESSION_CLOSED }
if s.State == dead {
    // 尝试重连
    if err := reconnect(s); err != nil { return TRANSPORT_LOST }
}

s.execMu.Lock(); defer s.execMu.Unlock()      // 同会话串行
s.state = busy; s.touch()

ctx, cancel := context.WithTimeout(parent, timeout)
defer cancel()
register in-flight cancel

res, err := s.transport.Exec(ctx, buildCommand(...), opts)
switch {
case errors.Is(err, context.DeadlineExceeded): res.RC = 124; res.TimedOut = true
case res.RC == 250: return CWD_UNAVAILABLE
}
if persistCwd && args.Cwd != "" { s.cwd = args.Cwd }
s.execCount++
return res
```

**事实声明**：本地超时只关闭 channel，远端进程可能仍在运行；
需要真正杀远端进程时显式传 `enforce_timeout=true`。这一点必须写进工具 description，不做归因。

### 6.4 关闭与断线清理

`Close(ctx, ref, opts)`：

1. `state = closing`；从 `active` 摘除，避免 reaper 与 exec 再命中。
2. 非 `force` 时等待 in-flight 最多 `CloseGrace`；到点则调用全部已注册的 `cancel()`。
3. `transport.Close()`（幂等，捕获异常但记日志）；释放私钥内存引用、清 timer。
4. `state = closed`，记录 `closedAt`，压入 `history`（环形，上限 `cfg.HistorySize`）。
5. 返回 `CloseReport`。

`OnDisconnect(sessionID, reason)`：

- `state ∈ {closing, closed}` → 只做资源清理，不重连、不覆盖 `lastError`。
- 否则 → `state = dead`、`lastError = reason`、中止全部 in-flight
  （每个 exec 返回 `TRANSPORT_LOST` + hint「用 `ssh_start` 同名重建」）。
- **记录不删**：`ssh_list {include_closed:true}` 可查，便于事后取证；由 `history` 上限与 reaper GC。

**Go 断线检测**：`x/crypto/ssh` 的 `Client.Wait()` 在连接断开时返回错误。
传输层起一个 goroutine 常驻 `client.Wait()`，拿到错误即触发 `OnDisconnect`。
这与 `ssh2` 的 `'close'` 事件等价，且是 Go 官方推荐用法。

`Shutdown(ctx)`：`CloseAll()` + 停 reaper + `transport.Close()` 兜底；
由 `SIGINT` / `SIGTERM` / stdin 关闭 / 未捕获 panic 触发，**保证不残留 SSH 连接与 goroutine**。

### 6.5 超时矩阵与 reaper

| 类别     | 参数                 | 默认   | 行为                        |
| ------ | ------------------ | ---- | ------------------------- |
| 连接     | `connect_timeout_s`  | 15    | `ssh.ClientConfig.Timeout` → `CONNECT_TIMEOUT` |
| 命令     | `timeout_s`          | 60    | 关闭 channel → `rc=124`        |
| 输出     | `max_output_bytes`   | 1 MiB | 截断 + `truncated=true`（非错误）  |
| 空闲     | `idle_ttl_s`         | 1800  | reaper `Close(reason="idle_timeout")` |
| 绝对     | `max_lifetime_s`     | 14400 | reaper `Close(reason="max_lifetime")` |
| 并发     | `max_sessions`       | 16    | `ssh_start` → `SESSION_LIMIT`   |
| 关闭宽限   | `close_grace_ms`      | 2000  | 超时强制取消 in-flight        |

```
reaper = time.NewTicker(cfg.ReaperInterval)
reap(): for (s of active snapshot) {
    if (s.State in {busy, starting, closing}) continue
    if (!s.transport.IsAlive()) { onDisconnect(s.ID, "keepalive lost"); continue }
    if (now - s.lastUsedAt > s.spec.IdleTTL)      close(s.ID, {Reason: "idle_timeout"})
    else if (now - s.createdAt > cfg.MaxLifetime) close(s.ID, {Reason: "max_lifetime"})
    history 超过上限则丢弃最旧 tombstone
}
```

> **回收原因命名**：实现取一组稳定值，与 `ssh_close` 的 `reason="requested"` 并列。
> 早期草稿写的是 `idle`，实现时统一改为 `idle_timeout` —— 因为 `idle` 既是「空闲状态」也是「回收原因」，
> 混用会让调用方分不清「现在空闲」还是「因空闲被回收」。
>
> `CloseReport.Reason` 的完整取值集合：

> | reason | 触发来源 |
> |---|---|
> | `requested` | 显式 `ssh_close` |
> | `close_all` | `ssh_close {all:true}` |
> | `replaced` | 同名会话被 `on_exists: replace` 顶替 |
> | `idle_timeout` | reaper 空闲回收 |
> | `max_lifetime` | reaper 绝对存活上限 |
> | `connection_lost` | reaper 发现连接已死 |

**Go 特有要求**：`time.Ticker` 必须 `Stop()`，且 reaper goroutine 要在
`Shutdown` 时被等待退出（用 `sync.WaitGroup` 或 `context` 取消）。
Go 的 GC 不会回收未停止的 ticker，会造成进程无法自然退出。

### 6.6 隔离性保证（逐项验收）

| 状态       | 归属                | 隔离机制                      | 验收用例 |
| -------- | ----------------- | -------------------------- | ---- |
| SSH 连接   | 每会话一个 `*ssh.Client` | 无共享 Client、无全局 socket 复用   | T1    |
| `cwd` / `env` | `Session` 实例字段         | `Describe()` 返回快照；写入仅经本会话 `execMu` | T2    |
| 执行序列    | 每会话 `execMu`            | 同会话串行；不同会话可并行            | T3    |
| stdout / stderr | 每次 exec 局部缓冲          | 不写共享 buffer；`structuredContent` 只取本次字节数 | T4   |
| 超时 / 取消   | 每次 exec 局部 `context.CancelFunc` | 只取消本次 session            | T5    |
| 关闭影响面    | 按 `session.ID` 定位         | `ssh_close A` 不影响 B 的任何字段与连接    | T6    |
| 断线影响面    | `OnDisconnect(id)`         | A 断线不触发 B 重连、不改 B 状态        | T7    |
| 日志       | 每条带 `sessionId`         | 结构化字段，不靠文本拼接            | T8    |
| 密钥 / 指纹库  | 全局只读 + 写锁             | 只影响 host key 校验，不承载会话状态；返回值不含私钥 | T9   |

**Go 并发安全要点**：
- `Session` 的可变字段全部由 `s.mu` 保护；`execMu` 单独保护执行序列。
- `Store` 的 `active` / `history` / `pending` 由 `s.mu` 保护。
- `Describe()` 在锁内**拷贝**快照后返回，不把内部 map/slice 引用泄漏出去。
- `Env` map 复制后再返回（`maps.Clone`），避免调用方改动内部状态。

### 6.7 `ssh_install`：免密登录

**密钥生成（零外部依赖，纯 Go）**：

```go
// ed25519
pub, priv, err := ed25519.GenerateKey(rand.Reader)
// ssh.MarshalPrivateKey(priv, "ssh-mcp") → OpenSSH PEM
// ssh.MarshalAuthorizedKey(pub) → "ssh-ed25519 AAAA... ssh-mcp"

// rsa 3072
priv, err := rsa.GenerateKey(rand.Reader, 3072)
// ssh.MarshalPrivateKey(priv, "ssh-mcp")
```

`x/crypto/ssh` 的 `marshalOpenSSHPrivateKey` 明确支持 `*ed25519.PrivateKey` 与 `*rsa.PrivateKey`，
输出标准 OpenSSH 私有密钥格式（PEM），`ssh.ParsePrivateKey` 可直接读回。

**流程**：

```
1. 参数校验；若 Password 非空 → INVALID_ARG（提示用环境变量或人工命令）
2. 展开 ~；force=false 且密钥对已存在 → 不覆盖，直接进入验证
3. ensureKeyPair() → { privateKeyPath, publicKey, fingerprintSha256 }
4. verifyPasswordless()  // 用 privateKey 连接 + exec 'printf ok'，短超时
   ├─ 成功 → { installed:true, verified:true, method:"already" }   // 不碰远端
   └─ 失败 → 5
5. 若 os.Getenv("SSH_MCP_BOOTSTRAP_PASSWORD") 非空：
     a. 密码认证连接一次（host key 校验仍生效）
     b. exec 幂等追加：
        mkdir -p ~/.ssh && chmod 700 ~/.ssh
        grep -qF '<pubkey>' ~/.ssh/authorized_keys 2>/dev/null ||
          printf '%s\n' '<pubkey>' >> ~/.ssh/authorized_keys
        chmod 600 ~/.ssh/authorized_keys
     c. os.Unsetenv("SSH_MCP_BOOTSTRAP_PASSWORD")   // defer 中执行
     d. 复验 → { method:"auto", installed:true, verified }
        失败 → INSTALL_FAILED + 原始 stderr（密码不得出现在其中）
   否则：
     返回 { method:"manual_required", manual_command, next_action }
     manual_command 同时给 sh 版与 PowerShell 版，供用户在自己终端执行一次
6. verify_only=true 时只跑第 4 步
```

**红线**：`public_key` 可返回（公钥非敏感）；私钥内容、密码、密码长度、认证尝试细节
一律不进返回值 / 日志 / 异常。`manual_command` 里只含公钥，不含密码。

**文件权限**：POSIX 下目录 `0700`、私钥 `0600`、公钥 `0644`。
Windows 下不做 chmod（依赖用户目录 ACL），但会在 `hints` 中提示。

### 6.8 启动与退出序列

> ⚠️ **v0.4.0 更新**：进程入口已从裸 `main` 改为 **cobra 命令树**（见 §7.7）。
> 下表描述的装配步骤**未变**，只是搬到了 `internal/cli/root.go` 的 `assemble()`。
> `main.go` 现在只做三件事：注入编译期版本号、调 `cli.Execute()`、panic 兜底。

```go
// cmd/ssh-mcp/main.go —— 只做入口转发，不含任何协议逻辑
func main() {
    // panic 兜底：任何未捕获 panic 都必须写 stderr（stdout 是协议帧，绝不能写），
    // 并保证 SSH 连接与 goroutine 被清理，避免残留半开连接。
    defer cli.RecoverPanic()

    // 编译期注入的版本信息覆盖默认值（internal/version 是唯一来源）。
    if buildVersion != "" { version.Version = buildVersion }
    if buildCommit != "" { version.Commit = buildCommit }
    if buildTimestamp != "" { version.BuildTime = buildTimestamp }

    os.Exit(cli.Execute())
}
```

```go
// internal/cli/root.go —— assemble() 负责装配，serve 与其它子命令共用
func assemble(gf globalFlags) (*tools.Runtime, *sdk.Server, func(), error) {
    cfg, err := config.Load(gf.configFile)
    if err != nil { return nil, nil, nil, fmt.Errorf("加载配置失败: %w", err) }
    if gf.logLevel != "" { cfg.LogLevel = gf.logLevel }

    logx.Init(cfg.LogLevel)                    // stderr only
    kh, err := sshx.NewKnownHostStore(cfg.KnownHostsFile, cfg.StrictHostKey)
    if err != nil { return nil, nil, nil, fmt.Errorf("初始化 known_hosts 失败: %w", err) }

    // 解析 ~/.ssh/config：主机别名（如 dev）→ 实际地址 / 用户 / 端口。
    // 解析失败不致命 —— 没有 config 文件是正常状态。
    sshCfg, cfgErr := sshconfig.Load(cfg.SSHConfigFile)
    if cfgErr != nil { logx.Error("ssh_config", cfgErr) }

    rt := &tools.Runtime{Config: cfg, Store: session.NewStore(cfg, kh), KnownHosts: kh, SSHConfig: sshCfg}
    srv, err := mcpframework.New(rt)          // 注册 6 个工具
    if err != nil { return nil, nil, nil, fmt.Errorf("创建 MCP Server 失败: %w", err) }

    cleanup := func() { rt.Store.Shutdown(context.Background()) }
    return rt, srv, cleanup, nil
}
```

**退出信号处理**（`internal/cli/root.go` 的 `signalContext()`）：

```go
func signalContext() (context.Context, context.CancelFunc) {
    ctx, cancel := context.WithCancel(context.Background())
    go func() {
        sig := make(chan os.Signal, 1)
        signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
        <-sig
        cancel()
    }()
    return ctx, cancel
}
```

> **`recover()` 的位置约束**：`defer recover()` 必须放在 `main` 的**第一行**，
> 否则 `config.Load` 之前的 panic 会绕过它。且 `recover()` 后必须 `os.Exit(1)`——
> 否则 `main` 返回时进程以 exit code 0 退出，客户端会误判为「正常结束」。
> `debug.Stack()` 只写 stderr，**不进 MCP 返回值**。

> ❌ **反面教材 —— 不要写这样的退出钩子**：
> ```go
> go func() {
>     // stdin 关闭表示客户端退出
>     _, _ = io.Copy(io.Discard, os.Stdin)
>     cancel()
> }()
> ```
> 这会与 SDK 的 `StdioTransport` **抢 stdin**，把 JSON-RPC 帧吞掉，
> 导致所有真实 MCP 客户端握手超时。详见 §7.4.1。
> 正确做法：客户端关闭 stdin 时，SDK 的 `ioConn` 读到 `io.EOF`，
> `srv.Run` 返回，`main` 自然退出 —— **不需要额外的 stdin 读者**。

| 步 | 动作 | 归属 |
|---|---|---|
| 1 | 加载配置、初始化 stderr 日志 | 本项目 |
| 2 | 创建 `Store` + host key store | 本项目 |
| 3 | 创建 `mcp.Server`、注册 6 个工具、连接传输（stdio / HTTP） | **SDK + `framework.go` 装配** |
| 4 | 启动 idle reaper（`time.Ticker`） | 本项目 |
| 5 | 注册 SIGINT / SIGTERM 钩子（**不注册 stdin 读者**） | 本项目 |
| 6 | 退出时先 `Store.Shutdown()` 再结束 | 本项目 |

- 错误边界在 `framework.go` 统一：`*mcperrors.Error` 直接返回；未知异常 → `INTERNAL`，
  完整堆栈只写 stderr，**不回传客户端**。
- 参数校验失败由 SDK 在进 handler 前返回错误；业务层不重复校验类型，只校验语义
  （如 `env` 键、`cwd` 注入、会话存在性）。

---

## 7. 调用入口

### 7.1 `code/go.mod` 关键字段

```
module github.com/meanshe/ssh-mcp

go 1.25.0

require (
    github.com/modelcontextprotocol/go-sdk v1.8.0
    github.com/spf13/cobra v1.10.2
    golang.org/x/crypto v0.54.0
)

require (
    github.com/google/jsonschema-go v0.4.3 // indirect
    github.com/spf13/pflag v1.0.9 // indirect
)
```

**版本基线选择理由**：

| 依赖                | 版本   | Go 要求    | 说明                                    |
| ------------------ | ----- | -------- | ------------------------------------- |
| `go-sdk`           | v1.8.0 | `go 1.25.0` | MCP 协议组织官方 SDK，最新版                |
| `x/crypto`         | v0.54.0 | `go 1.25.0` | `v0.59.0` 要求 Go 1.26；v0.54.0 已具备本项目全部所需 API（已逐一核实） |
| `cobra`            | v1.10.2 | `go 1.24.0` | 命令行框架；只用于 CLI 装配，不进协议层                     |
| `jsonschema-go`    | v0.4.3 | —        | 由 go-sdk 间接引入，用于 schema 推断与校验         |

> **构建机 Go 版本要求：≥ 1.25.0。** 本机为 `go1.26.8`，可直接构建。
> 若构建机只有 Go 1.24，则需降级 go-sdk 至更早版本，并重新核实 `AddTool` 泛型签名。

### 7.2 交叉编译（多架构静态二进制）

以下为手动编译示例；正式分发请用 `build.sh deploy`，它在临时 stage 内生成
`bin/ssh-mcp` 并直接打包，不在 `dist/` 留下裸二进制。

```bash
# linux/amd64（x86 服务器）
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
    -ldflags="-s -w" -o dist/ssh-mcp-linux-amd64 ./cmd/ssh-mcp

# linux/arm64（64 位 ARM 板卡）
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath \
    -ldflags="-s -w" -o dist/ssh-mcp-linux-arm64 ./cmd/ssh-mcp

# linux/armv5（32 位 ARM 板卡基线，GOARM=5 兼容 Cortex-A7 / A8 / A9）
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=5 go build -trimpath \
    -ldflags="-s -w" -o dist/ssh-mcp-linux-armv5 ./cmd/ssh-mcp

# linux/armv7（32 位 ARM 板卡，GOARM=7 对应 Cortex-A7 及以上）
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath \
    -ldflags="-s -w" -o dist/ssh-mcp-linux-armv7 ./cmd/ssh-mcp
```

- `CGO_ENABLED=0` → 纯静态，**目标机不需要 glibc 版本匹配**（板卡常见 glibc 2.23 / Ubuntu 16.04）。
- `-trimpath` → 去掉构建机绝对路径，减小体积、便于复现。
- `-ldflags="-s -w"` → 去符号表与调试信息。
- 交叉编译产物在 **Windows 构建机** 上用 Git Bash / PowerShell 均可，**不需要目标机参与编译**。

构建入口收敛到仓库根目录的 `build.sh`（Linux/Git Bash）与 `build.cmd`（Windows），
两者指令语义一致，产物统一输出到根目录 `dist/`：

```bash
./build.sh           # all：vet + test + 当前平台二进制 + 全平台分发包
./build.sh dev       # 只构建当前平台二进制
./build.sh deploy    # 全平台交叉编译 + Unix 风格分发包 + 独立 .sha256
./build.sh clean     # 删除 dist/
```

默认架构集合：`linux/amd64` `linux/arm64` `linux/arm` `linux/armv7` `windows/amd64`。
`deploy` 不保留交叉编译裸二进制与暂存目录，`dist/packages/` 只留归档及同名 `.sha256`。
归档命名：`<产品>-<版本><阶段>-<OS>-<架构>[-<语言标签>].<扩展名>`。
阶段由 `STAGE=alpha|beta|rc|final`（默认 `final`，正式版无标记）与 `STAGE_NUM` 控制；
语言标签默认省略，表示默认中文；非中文构建由 `LOCALE` 指定，采用 Unicode CLDR
下划线 locale identifier（`en_US`），`zh_Hans_CN` / `zh_Hant_TW` 可显式带脚本码（ISO 15924）；
`LOCALE=none` 同样省略该字段。
`-` 切顶层字段，`_` 只在语言字段内切 language/script/REGION；
BCP 47 的 `zh-Hans-CN` 因含 `-` 会与字段分隔符冲突，脚本拒绝该写法。
示例：`ssh-mcp-1.0.0-linux-arm64.tar.gz`（正式版，默认中文）、`ssh-mcp-1.0.0-rc2-linux-arm64-en_US.tar.gz`（候选版）。
包内布局：`bin/`、`etc/ssh_mcp/`、`man/`、`lib/`、`includes/`、`var/logs/`；
可执行文件固定为 `bin/ssh-mcp`（Windows 为 `bin/ssh-mcp.exe`）。

| 构建目标 | `GOARCH` / `GOARM` | 归档平台后缀 | 说明 |
|---|---|---|---|
| `linux/amd64` | `amd64` / — | `linux-amd64` | x86 服务器 |
| `linux/arm64` | `arm64` / `v8.0` | `linux-arm64` | 64 位 ARM 板卡 |
| `linux/arm` | `arm` / `5` | `linux-armv5` | 32 位 ARM 基线，指令集要求最低 |
| `linux/armv7` | `arm` / `7` | `linux-armv7` | 32 位 ARM，启用 ARMv7 指令集 |

> **`linux/arm` 与 `linux/armv7` 必须区分**。早期架构映射只处理 `armv7`，
> `arm` 分支落到了默认的 `GOARM=""`，Go 按默认值同样产出 `GOARM=7`，
> 导致两个产物字节完全相同（MD5 一致），`linux/arm` 名义上覆盖更老的板卡，
> 实际却带 ARMv7 指令集，老硬件上会 `Illegal instruction`。
> 现 `linux/arm` 显式用 `GOARM=5`，归档平台后缀相应改为 `linux-armv5` 以标出指令集版本。

Windows 用 `build.cmd`，指令与 `build.sh` 相同：

```
build.cmd         # all
build.cmd dev
build.cmd deploy
build.cmd clean
```

单测与竞态检测可直接进入 code/ 运行：

```
cd code && go test ./...
cd code && go test -race ./...
```

### 7.3 MCP 客户端配置（`.mcp.json.example`）

```json
{
  "mcpServers": {
    "ssh": {
      "command": "/usr/local/bin/ssh-mcp",
      "args": [],
      "env": {
        "SSH_MCP_DEFAULT_USER": "root",
        "SSH_MCP_IDENTITY_FILE": "~/.ssh/id_ed25519_ssh_mcp",
        "SSH_MCP_SESSION_TTL_S": "1800"
      }
    }
  }
}
```

**Windows 客户端**（如 WorkBuddy 桌面端）：

```json
{
  "mcpServers": {
    "ssh": {
      "command": "E:/tools/ssh-mcp/ssh-mcp.exe",
      "env": {
        "SSH_MCP_DEFAULT_USER": "root"
      }
    }
  }
}
```

首次配对才需要临时加 `"SSH_MCP_BOOTSTRAP_PASSWORD": "<一次值>"`，验证成功后**从配置里删掉**。

> **相对路径不生效**：MCP 客户端以自身工作目录启动子进程，
> `command` 必须是**绝对路径**。

### 7.4 stdio 硬约束

- `stdout` 由 SDK `mcp.StdioTransport` 独占；项目代码**禁止** `fmt.Println` /
  `os.Stdout.Write` / `log.New(os.Stdout, ...)`。
- 日志走 `stderr`，格式 `[ISO] [level] [sessionId] message`；`LogLevel` 控制。
- **Go 特有风险**：`log` 包的**默认输出是 stderr**（安全），
  但 `log.SetOutput(os.Stdout)` 一旦被误用就会污染协议流；
  `internal/logx` 封装时固定 `os.Stderr`，并在初始化时显式断言。
- **Go 特有风险 2**：`panic` 的默认行为是向 **stderr** 打印后退出，不会污染 stdout，
  但会直接杀死进程。`main` 必须 `defer recover()`，把 panic 转成日志 + 有序退出。
- 所有配置、错误文本使用 UTF-8；远端输出按 UTF-8 解码，非法字节以 replacement char 保留。

#### 7.4.1 stdin 只能有一个读者（实测踩过的坑）

SDK 的 `StdioTransport` **独占** `os.Stdin` 来读 JSON-RPC 帧。
项目代码**禁止**再起 goroutine 读 `os.Stdin`：

```go
// ❌ 绝对不要这样写：会与 SDK 抢 stdin，把 JSON-RPC 帧吞掉
go func() {
    _, _ = io.Copy(io.Discard, os.Stdin)
    cancel()
}()
```

这类「顺手把 stdin 读到 EOF 就退出」的写法会让**所有真实 MCP 客户端握手超时**，
而进程内 `InMemoryTransports` 测试完全正常 —— 属于典型的「测试通过但生产挂死」。

**退出时序**（正确做法）：

| 触发条件 | 行为 |
|---|---|
| 客户端关闭 stdin | SDK 的 `ioConn` 读到 `io.EOF`，`srv.Run` 返回，`main` 自然退出 |
| 收到 `SIGINT` / `SIGTERM` | `signal.Notify` → `cancel()` → `srv.Run` 返回 → 有序退出 |

即：**不需要**额外的 stdin 读者来感知断开。

> 回归防护：`code/tests/stdio_test.go` 用 `sdk.CommandTransport` 拉起**真实编译产物**
> 完成 initialize + tools/list，作为这一条约束的守护测试。

### 7.5 配置优先级

`os.Getenv("SSH_MCP_*")` > `code/config/config.env`（shell 风格 `KEY="value"`，
支持 `#` 注释与 `${VAR}` 展开） > 内置默认。

### 7.6 协议代际与兼容策略（上线前必查）

**背景**：MCP 2026-07-28 起为无状态 modern（移除 `initialize` 握手与 `Mcp-Session-Id`，
新增 `server/discover`）；2025-11-25 及更早为 legacy。两代并非自动互通。

官方 Go SDK `v1.8.0` 支持多个协议版本，并会在连接时协商：

```
2026-07-28  2025-11-25  2025-06-18  2025-03-26  2024-11-05
```

SDK 的客户端侧逻辑：先探测 `server/discover`，若服务端不支持则回退到 `initialize` 握手；
协商失败时回落到 `2025-11-25`。**服务端默认兼容多个版本**，比 TS 版 v2 单一 modern 的情况更宽松。

| 客户端 era         | 服务端（go-sdk v1.8.0） | 结果                     |
| ----------------- | ------------------- | ---------------------- |
| modern（2026-07-28） | 默认                | ✅                     |
| legacy（2025-11-25） | 默认                | ✅（SDK 自动协商回落）        |
| 更早（2025-06-18 等）  | 默认                | ✅（SDK 支持列表内均可）         |

**可选收窄**（不推荐默认启用）：

```go
srv := mcp.NewServer(&mcp.Implementation{...}, &mcp.ServerOptions{
    SupportedProtocolVersions: []string{"2025-06-18", "2025-03-26"},
})
```

**上线前必做**：用 MCP Inspector 对目标二进制发一次 `tools/list`，
并让目标客户端实际跑一次 `ssh_start`，确认 era 与参数校验行为。

**代际切换影响面**：`internal/mcp/framework.go` 是**唯一**接触 SDK 的文件。
若未来需要换 SDK 代际，只替换该文件的 import 与 `AddTool` 调用形态，
`internal/tools/` 下的纯业务 handler 与 `internal/session/` 完全不受影响。

> 该风险**与 SSH 会话模型无关**：本项目 `session` 是 server-minted handle（SEP-2567），
> 由 `SessionStore` 自己持有，不依赖协议级会话；协议无状态化不会破坏 §6 的状态机与隔离设计。

### 7.7 命令行与常驻传输（v0.4.0）

#### 7.7.1 命令树

`internal/cli` 用 `github.com/spf13/cobra v1.10.2` 构建命令树。

```
ssh-mcp [命令] [参数]

  serve       启动 MCP 服务（stdio / Streamable HTTP）
  token       生成 MCP 访问 token
  version     查看版本号
  stop        停止后台常驻的 ssh-mcp 进程
```

**全局参数**（所有子命令可用）：

| 参数 | 默认 | 说明 |
|---|---|---|
| `--config <路径>` | 依次尝试 `./config/config.env`、`./config.env`、`~/.config/ssh-mcp/config.env` | 指定配置文件 |
| `--log-level <级别>` | 配置文件里的值 | 覆盖日志级别 |

**兼容约束**：根命令**不带子命令时默认执行 `serve`**。
历史上 `ssh-mcp` 就是直接跑 stdio 服务端的，MCP 客户端配置里往往不带 `args`，
加子命令不能破坏这种已有配置。

**输出流约定**（重要）：

| 命令 | 输出流 | 理由 |
|---|---|---|
| `version` / `token` | **stdout** | 显式结果，要被脚本捕获（`$(ssh-mcp version --short)`） |
| `serve` / `stop` | stdout（人读信息） | 与 cobra 默认一致 |
| 全部日志 | **stderr** | stdout 在 stdio 传输下是 JSON-RPC 协议帧 |

cobra 的 `Print` / `Printf` **默认写 stderr**，因此根命令必须显式
`root.SetOut(os.Stdout)`，否则 `version` / `token` 的输出无法被管道捕获。

> 这不影响 stdio 传输模式 —— 该模式走 SDK 的 `StdioTransport`，直接写 `os.Stdout`，
> 不经过 cobra 的输出层。

#### 7.7.2 `version` 子命令

```
ssh-mcp version          # 完整信息
ssh-mcp version --short  # 只输出版本号，便于脚本捕获
```

输出字段：`version` / `commit` / `build_time` / `go` / `platform`。

**版本号单一来源**：全部来自 `internal/version` 包：

```go
package version

var Version   = "0.4.0"
var Commit    = "dev"
var BuildTime = "unknown"
```

编译期由 ldflags 注入（见 `Makefile`）：

```
-X github.com/meanshe/ssh-mcp/internal/version.Version=$(VERSION)
-X github.com/meanshe/ssh-mcp/internal/version.Commit=$(COMMIT)
-X github.com/meanshe/ssh-mcp/internal/version.BuildTime=$(BUILD_TIME)
```

`internal/cli` 与 `internal/mcp`（协议层 `serverInfo.version`）**都引用这一个包**，
避免两处各写一个常量导致的版本漂移。
独立成包而不是放在 `internal/cli`，是因为 `internal/cli` 要 import `internal/mcp`，
若版本号放在 `internal/cli` 会形成循环依赖。

#### 7.7.3 `token` 子命令

token 是 **MCP HTTP 接入的唯一凭据**。

```
ssh-mcp token            # 复用已有 token，没有则生成
ssh-mcp token --show     # 只打印当前 token，不生成
ssh-mcp token --rotate   # 强制轮换，旧 token 立即失效
ssh-mcp token --force    # 强制重新生成（等价于 --rotate）
ssh-mcp token --path X   # 指定 token 文件路径
```

**生成规则**：

| 项 | 值 | 理由 |
|---|---|---|
| 熵源 | `crypto/rand` | 不可预测；`math/rand` 绝不可用于凭据 |
| 长度 | 32 字节 = 256 bit | 足以抵抗离线暴力猜测 |
| 编码 | `base64.RawURLEncoding` | 43 字符，字符集 `[A-Za-z0-9_-]`，可直接进 HTTP 头与 URL 查询参数 |
| 文件权限 | `0600` | 只有属主可读写 |
| 父目录权限 | `0700` | `~/.config/ssh-mcp/` 不对其他用户开放 |

**写入方式**：`os.Remove(path)` → `os.WriteFile(path, ..., 0o600)` → `os.Chmod(path, 0o600)`。
先删后建是为了避免旧文件残留更宽的权限位；显式 `chmod` 是为了防 umask 与
「文件已存在」带来的意外。

**比对方式**：`crypto/subtle.ConstantTimeCompare`。
逐字节提前返回会让攻击者通过响应时间侧信道逐位猜测 token。

**路径优先级**（四级）：

```
--path 参数 > SSH_MCP_TOKEN_FILE 环境变量 > 配置文件里的 SSH_MCP_TOKEN_FILE > ~/.config/ssh-mcp/token
```

配置文件项通过 `config.LookupFileValue(path, key)` 读取 —— 该函数**不构造完整 `Config`**，
也不触碰一次性环境变量（引导密码），配置文件解析失败时返回「未找到」而不让命令失败。

**幂等语义**：`EnsureToken` 在 token 已存在时**原样返回**，只有不存在才生成。
这样客户端不必因为服务重启而重新配置；轮换是显式动作（`--rotate`）。

#### 7.7.4 `serve` 子命令

```
ssh-mcp serve                                        # stdio（默认）
ssh-mcp serve --http --addr 0.0.0.0:8080             # Streamable HTTP 常驻
ssh-mcp serve --http --daemon --pid-file /var/run/ssh-mcp.pid   # 后台常驻
```

| 参数 | 默认 | 说明 |
|---|---|---|
| `--http` | 关 | 切换到 Streamable HTTP 传输 |
| `--addr` | `127.0.0.1:8080` | HTTP 监听地址 |
| `--token-file` | 见 §7.7.3 | token 文件路径 |
| `--pid-file` | 无 | 写进程 PID，便于外部管理 |
| `--log-file` | 与 pid/token 同目录的 `ssh-mcp.log` | 后台模式的日志落盘路径 |
| `--daemon` | 关 | 转入后台运行（**仅 HTTP 模式**） |
| `--no-auth` | 关 | 关闭 token 鉴权（**仅限隔离网络**） |
| `--session-timeout` | `0`（不回收） | HTTP 侧 MCP 会话空闲回收时间 |

**stdio 模式**的约束与 §7.4 完全一致：不得另起 goroutine 读 `os.Stdin`。

**HTTP 模式**：

```
客户端 ──HTTP POST──▶ tokenAuth 中间件 ──▶ sdk.StreamableHTTPHandler ──▶ MCP Server
```

- `sdk.NewStreamableHTTPHandler(getServer, opts)` 负责 MCP 协议本身。
- `tokenAuth` 是外面套的一层中间件，校验 `Authorization: Bearer <token>`；
  兼容 `?token=<token>` 查询参数（部分客户端只能配 URL）。
- 校验失败返回 `401` + `WWW-Authenticate: Bearer realm="ssh-mcp"`。
- `http.Server` 设 `ReadHeaderTimeout: 10s`，防慢速头部攻击。
- 收到 `SIGINT` / `SIGTERM` → `Shutdown(ctx)`，超时 10s。

**daemon 模式**：

采用「父进程 exec 子进程，父进程等子进程写好 pid 文件后退出」的方式，
不依赖平台特有的 `fork`，跨 Linux / Windows 行为一致。

| 平台 | 脱离终端 | 终止 | 探活 |
|---|---|---|---|
| Linux / Unix | `syscall.SysProcAttr{Setsid: true}` | `syscall.SIGTERM` | 信号 0 探测 |
| Windows | `CREATE_NEW_PROCESS_GROUP \| CREATE_BREAKAWAY_FROM_JOB`（失败降级为仅 `CREATE_NEW_PROCESS_GROUP`） | `taskkill /PID <pid> /T`（失败升级 `/F`） | Win32 `OpenProcess` + `GetExitCodeProcess`，退出码 == `STILL_ACTIVE`(259) 即存活 |

> **Windows 探活必须走 Win32 API，不能靠 tasklist 文本匹配**。
> 早期实现用 `tasklist /FI "PID eq N"` 再匹配「没有运行 / No tasks」等**本地化提示语**，
> 在中文 Windows 上编码不匹配，导致**进程已退出却报未退出**。
> 中途改用「输出中是否包含该 PID 数字」仍不可靠 —— 提示语本身可能含数字。
> 现直接调用 `OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION)`：
> 打开失败即进程不存在；打开成功读 `GetExitCodeProcess`，
> 退出码为 `STILL_ACTIVE`(259) 表示仍在运行。与语言环境完全无关。

> **Windows 脱离作业对象**：只用 `CREATE_NEW_PROCESS_GROUP` 不足以让 daemon 在父进程
> 退出后存活 —— 父进程若身处 Job Object（IDE / CI runner / 服务包装器常见），
> 父作业关闭时子进程会一并被杀。因此附加 `CREATE_BREAKAWAY_FROM_JOB`；
> 该标志要求父作业允许 `BREAKAWAY_OK`，否则 `CreateProcess` 直接返回
> `ERROR_ACCESS_DENIED`，此时降级为不带该标志重新启动，保证服务仍能拉起。

**pid 文件与日志文件必须分开**：后台进程没有终端，stderr 必须重定向到文件。
若与 pid 文件共用同一个文件，日志行会追加到 pid 后面，`stop` 解析 pid 就失败。
`stopDaemon` 另外只取 pid 文件的**首行**做解析，作为第二重保险。

**`stop` 必须幂等**：常见场景是 daemon 被 `SIGKILL` / OOM / `taskkill /F` 杀掉，
此时自身的 `defer os.Remove(pidFile)` 不会执行，pid 文件残留。
重复执行 `stop` 不应报错，因此语义定义如下：

| pid 文件状态 | 进程状态 | `stop` 行为 |
|---|---|---|
| 不存在 | — | 打印「没有正在运行的进程」，返回成功 |
| 存在，内容非法 | — | 返回错误（内容损坏，不静默吞掉） |
| 存在，进程已死 | 已退出 | 删除残留 pid 文件，打印「已不在运行」，返回成功 |
| 存在，进程存活 | 存活 | 发终止信号（`--wait` 时轮询到进程消失），清理 pid 文件 |

进程确认退出后由 `stop` 兜底删除 pid 文件，避免强杀场景留下失效 pid。

#### 7.7.5 `stop` 子命令

```
ssh-mcp stop --pid-file /var/run/ssh-mcp.pid              # 只发信号
ssh-mcp stop --pid-file /var/run/ssh-mcp.pid --wait 10s   # 等到进程真正退出
```

`--wait` 会轮询到进程消失再返回，避免调用方紧接着重启时端口还没释放（`TIME_WAIT`）。

#### 7.7.6 MCP 客户端接入（HTTP）

```json
{
  "mcpServers": {
    "ssh": {
      "type": "http",
      "url": "http://172.16.40.125:8080",
      "headers": { "Authorization": "Bearer <token>" }
    }
  }
}
```

**安全边界**：HTTP 模式会暴露 SSH 执行能力。
默认只监听 `127.0.0.1`；要对外监听必须用 `--addr` 显式指定。
`--no-auth` 只应在完全隔离的测试网络里使用。

---

## 8. 错误处理

### 8.1 错误码表

| code | 触发条件 | hint（给用户/给 Agent 的下一步） |
|---|---|---|
| `INVALID_ARG` | 缺参、类型错、`env` 键非法、`port` 越界、`on_exists` 非法、`ssh_install` 传了 `password` | 指出具体字段与合法取值 |
| `SESSION_NOT_FOUND` | id/name 不存在或已被 GC | 用 `ssh_list` 查看现存会话 |
| `SESSION_CLOSED` | 对 closed/closing 会话 exec | 用 `ssh_start` 重新建会话 |
| `SESSION_DEAD` / `TRANSPORT_LOST` | 断线且重连失败 | 用 `ssh_start` 同名重建（会保留 name/cwd/env） |
| `SESSION_EXISTS` | `on_exists='error'` 且同名会话存活 | 改用 `reuse` / `replace`，或换 `name` |
| `SESSION_BUSY` | 同一会话排队等待超过 `timeout_s` | 等待前一个命令结束，或另开会话（`name` 不同） |
| `SESSION_LIMIT` | 达到 `max_sessions` | `ssh_close {all:true}` 或调大上限 |
| `CONNECT_TIMEOUT` | `ClientConfig.Timeout` 到期 | 检查 host/port/防火墙 |
| `AUTH_FAILED` | 私钥不被接受 | **跑 `ssh_install`**；确认 `identity_file` 指向那把密钥 |
| `HOST_KEY_REJECTED` | 指纹与库内不符 | 人工确认指纹后删除 `known_hosts` 对应行；**不自动覆盖** |
| `HOST_KEY_UNSUPPORTED` | `strict` 模式遇到未知主机 | 改用 `accept-new` 或人工写入 known_hosts |
| `CONNECTION_REFUSED` / `DNS_FAILURE` | 底层 socket / `net.DNSError` 原文 | 检查目标机 sshd 与地址 |
| `EXEC_TIMEOUT` | 本地 channel 超时（**非异常**，作为 `structuredContent.code` 返回，`rc=124`） | 增大 `timeout_s`；需杀远端进程用 `enforce_timeout=true` |
| `CWD_UNAVAILABLE` | rc 250 | 检查 `cwd` 是否存在/可进入 |
| `KEYGEN_FAILED` | 密钥生成失败 | 给出可复制的 `ssh-keygen` 命令 |
| `INSTALL_FAILED` | 公钥写入或复验失败 | 附原始 stderr（已脱敏），提示人工命令 |
| `INTERNAL` | 未知异常 / panic | 完整堆栈只写 stderr，不回传客户端 |

### 8.2 渲染规则

**关键约束（D3 事实 #6）**：SDK 会**无条件覆盖**业务层填入的 `StructuredContent`。
因此错误结果也**必须**走强类型 `Out`，不能手工构造 `CallToolResult`。

处理方式：每个工具的 `Out` struct 里包含可选的 `Code` / `Message` / `Hint` 字段。
错误路径返回 `out`（带错误字段）+ `err`：

```go
out := ExecOutput{OK: false, Code: string(code), Message: msg, Hint: hint}
return out, err   // SDK 自动包成 IsError=true
```

SDK 行为（源码核实）：
- `err != nil` → 生成 `CallToolResult{IsError: true, Content: [TextContent{err.Error()}]}`；
- `err != nil` 时**不会**填充 `StructuredContent`（源码中 `outval` 赋值在 `err` 分支之后）。

**因此错误结果的 `structuredContent` 会缺失**。为保证「工具层只回事实」的契约与可观测性，
采用**双通道**设计：

- **成功路径**：`return out, nil` → SDK 填 `StructuredContent` + JSON 文本块。
- **失败路径**：`return out, err` → SDK 填 `IsError=true` 的文本块（错误消息）。
  同时**在 `err` 的 message 中已包含** code / message / hint 三要素，
  保证客户端在文本块里就能拿到全部可操作信息。

若后续需要失败时也有 `structuredContent`，有两条路：
1. 返回 `err == nil` + `out.OK=false`，并在 `out` 里带全字段 → SDK 会填 `StructuredContent`，
   但 `IsError` 为 `false`（**不推荐**，会丢失错误语义）。
2. 在 `framework.go` 里手动构造 `*mcp.CallToolResult`（含 `StructuredContent` 与 `IsError`）
   并 `return res, out, nil` → SDK 只在 `res.Content == nil` 时补文本块，
   `res.StructuredContent` 仍会被覆盖成 `out` 的 JSON。

> **本项目采纳方案**：失败路径返回 `out, err`，错误三要素进文本块；
> 同时 `out` 里带 `Code`/`Message`/`Hint` 以便将来切换到方案 2 时零改动。
> 这一点在实现阶段必须用集成测试断言（U13）。

**文本块格式**（由 `mcperrors.Error.Error()` 唯一渲染，见 §5.4）：

```
<CODE>: <message>
提示：<hint>
原始错误：<detail[:512]>
```

- 三要素齐全：`<CODE>` 让 Agent 可编程分支，`<hint>` 给出可执行的下一步，
  `<detail>` 保留底层原文供取证。
- `detail` 截断 512 字节；密钥路径可出现，**私钥内容/密码绝不出现**。
- 非致命异常（`truncated`、`decode_errors`）**不置 isError**，只进 `structuredContent`。
- 参数校验失败由 SDK 在进 handler 前返回，错误文案形如
  `validating "arguments": validating root: unexpected additional properties ["xxx"]`；
  业务层只校验语义。

### 8.3 敏感信息红线

- 密码：不进参数、不进 `Config`（用后 `os.Unsetenv`）、不进日志、不进返回值、不进异常。
- 私钥：只在 `Connect()` 内 `ssh.ParsePrivateKey` 读取，不作为会话字段长期持有；`Describe()` 不含。
- 远端输出：按调用返回，不做脱敏（调用方自行负责），但**不写入全局日志**。

---

## 9. 测试策略与验收

### 9.1 单元测试（标准库 `testing`）

| 编号 | 用例 | 断言要点 |
|---|---|---|
| U1 | `ValidateName` / `NewID` | 合法/非法边界、ID 格式、唯一性 |
| U2 | `shellQuote` / `buildCommand` | `'` / `$(...)` / 换行注入被正确转义；env 键校验 |
| U3 | `AcquireOrCreate` singleflight | 同名并发 10 次只建 1 个连接（用 `sync.WaitGroup` + 计数断言） |
| U4 | 复用语义 | `reuse` / `error` / `replace` 三分支；`dead` 走重建且 `generation++` |
| U5 | 隔离 T1–T9 | 见 §6.6 表格 |
| U6 | reaper | 注入时钟接口：idle / max_lifetime 分别触发，`busy` 不被回收 |
| U7 | 断线 | mock 传输触发 `OnDisconnect` → `dead`、in-flight 收到 `TRANSPORT_LOST`、B 不受影响 |
| U8 | 超时 & 截断 | `rc=124`、截断标志、字节数准确 |
| U9 | 错误映射 | 每个 `errors.Code` 至少一条，断言 `hint` 存在且不含密码 |
| U10 | `config` 优先级 | env > config.env > 默认；`Redact()` 无敏感值 |
| U11 | `ssh_install` | 已存在密钥不覆盖、`grep -qF` 幂等、密码不出现在任何输出 |
| U12 | 框架装配 | `framework.go` 注册 6 个工具；SDK 推断的 `inputSchema` 与 §5.6 参数表逐字段一致；无重复工具名 |
| U13 | 错误边界 | handler 返 `*mcperrors.Error` / 未知异常时结果 `IsError=true`；类型错误在进 handler 前被 SDK 拦截 |
| U14 | 协议代际 | `tools/list` 成功；SDK 协商出的协议版本在支持列表内 |
| U15 | 并发安全 | `go test -race ./...` 零告警；并发 `Describe` / `Exec` 无数据竞争 |
| U16 | schema 推断 | 断言 `additionalProperties=false`、`omitempty` 字段不进 `required`、`*bool` 为联合类型 |
| U17 | `quoteCwd` | `~` → `"$HOME"`、`~/x` → `"$HOME"/'x'`、普通路径单引号包裹；`cd '~'` 不再出现 |
| U18 | ssh config 解析 | `Lookup` 的 `ok` 语义（明确声明 vs 通配命中）、否定 pattern 否决整块、行尾 `#` 注释规则、通配 pattern |
| U19 | 别名参数优先级 | 显式参数 > 别名 > 全局默认；`Host *` 的 `HostName` 不改道 IP 直连；`ssh_install` 不继承 `IdentityFile` |
| U20 | CLI 命令树 | `version` / `token` / `serve` / `stop` 均存在；`version --short` 只输出版本号到 stdout |
| U21 | token 管理 | 生成 43 字符 base64url；文件 `0600`；`EnsureToken` 幂等；`RotateToken` 产生新值；`TokenMatches` 用恒定时间比较 |
| U22 | token 路径优先级 | `--path` > 环境变量 > 配置文件 > 默认路径（四级） |
| U23 | HTTP 鉴权 | 无 token → 401；错误 token → 401；正确 token → 200 且带 `WWW-Authenticate` |
| U24 | daemon 生命周期 | pid 文件只含 pid；日志独立成文件；`stop --wait` 能确认进程退出 |
| U25 | stdout 纯净 | 管道抓取期间 stdout 每行都是合法 JSON-RPC 帧，stderr 零字节 |
| U26 | `stop` 幂等 | pid 文件缺失 → 成功返回；进程已死且 pid 文件残留 → 清理文件并成功返回；pid 文件内容非法 → 返回错误 |
| U27 | 进程存活探测 | `processAlive` 对当前进程返回 true（覆盖 Unix 信号 0 与 Windows Win32 退出码两条实现） |

### 9.2 集成测试

**五层设计**：

1. **进程内端到端**：用 `sdk.NewInMemoryTransports()` 连接 SDK Client 与 Server，
   走真实的 `tools/list` / `tools/call`，验证框架注册、参数校验、结果封装三层。
   ```go
   ct, st := sdk.NewInMemoryTransports()
   ss, _ := srv.Connect(ctx, st, nil)
   cs, _ := sdk.NewClient(...).Connect(ctx, ct, nil)
   ```
2. **真实 SSH**：`tests/mockssh_test.go` 用 `x/crypto/ssh` 起一个本地 mock SSH 服务端
   （内存实现 `exec` 回显），验证 `ssh_start → ssh_exec ×N → ssh_list → ssh_close` 全链路；
   两会话并发；模拟服务端主动断链；模拟 `exec` 不返回触发超时。
3. **真实子进程 + 真实 stdio 帧**：`tests/stdio_test.go` 用 `sdk.CommandTransport`
   拉起**真实编译产物**，完成 initialize + tools/list。
   这一层专门守护「stdin 只能有一个读者」这条协议层硬约束 —— 进程内测试发现不了它。
4. **SSH config 别名端到端**：`tests/sshconfig_test.go` 用临时 ssh config 覆盖
   别名列表、过滤、实际目标解析、多别名隔离、配置文件缺失容错。
5. **stdout 纯净性**：`tests/stdout_purity_test.go` 用手工 `os.Pipe()` 建立旁路 tap：
   ```
   srv.stdout ──► pw ──► pr ──► tap goroutine ──┬──► tapW ──► tapR ──► SDK 客户端
                                                └──► raw 缓冲区（逐行 JSON 校验留档）
   ```
   同一份原始字节既喂给官方 SDK 客户端完成握手，又完整留档做逐行校验：
   非空行必须以 `{` 开头、能 `json.Unmarshal`、含 `jsonrpc` 字段；
   同时断言 stderr 抓取到 **0 字节**。
   观察窗口默认 20s，可用 `SSH_MCP_STDOUT_SOAK=5m` 拉长。

   > 为什么不直接用 `cmd.Stdout = outFile`：`sdk.CommandTransport` 内部会调用
   > `cmd.StdoutPipe()`，外部再预设 `cmd.Stdout` 会报 `exec: Stdout already set`。
   > 旁路 tap 用 `sdk.IOTransport` 接管，既避开冲突又能留档校验。

**Go 特有测试要求**：全部并发相关用例必须加 `-race`。

**真机验收工具**（非生产产物，`cmd/devcheck/`）：

| 工具 | 层次 | 验证内容 |
|---|---|---|
| `cmd/devcheck` | 业务层 | 直接调 Handler：`ssh_hosts` → `ssh_start` → `ssh_exec` → cwd 持久化 → 同名复用 → 第二会话隔离 → `ssh_list` → `ssh_close all` |
| `cmd/devcheck/mcpcheck` | 协议层 | 真实 MCP 客户端连真实服务端进程：握手 → `tools/list` → `ssh_hosts` → `ssh_start` → `ssh_exec` → `ssh_close` |

> `mcpcheck` 直接运行**已编译二进制**（必要时自动编译到临时目录），
> 不用 `go run` —— Windows 上 `go run` 的包装进程会干扰管道转发与进程生命周期。

### 9.3 验收清单（勾选式）

**W1 · 基础链路**
- [x] `go build ./...` 零错误；`go vet ./...` 零告警；`go test ./...` 全绿
- [x] `ssh-mcp` 二进制能被 MCP 客户端 `tools/list` 列出 6 个工具
- [x] `tools/list` 返回的 `inputSchema` 与 §5.6 参数表逐字段一致（SDK 推断，非手写）
- [x] `ssh_start` 建会话 → `ssh_exec "uname -a"` 返回真实输出与 rc（dev 真机验证）
- [x] `ssh_list` 字段与 `Info` 完全一致；`ssh_close` 后 `include_closed=true` 可见 tombstone
- [x] `go test -race ./...` 零告警

**W2 · 隔离与并发**
- [x] A/B 两会话 `cwd`、`env` 互不影响（§6.6 T1–T9 全绿）
- [x] 同一会话并发 5 次 `ssh_exec` 全部串行完成，输出无串台
- [x] `ssh_close A` 后 B 仍可 `ssh_exec`

**W3 · 生命周期**
- [x] 拔网线/杀 sshd → 会话变 `dead`，`ssh_exec` 得 `TRANSPORT_LOST` + 可操作 hint
- [x] `ssh_start` 同名重建后 `cwd`/`env`/`name` 保留、`generation` 递增
- [x] idle TTL 到点自动关闭，进程 `stdin` 关闭后无残留连接 / goroutine / ticker

**W4 · 免密登录**
- [x] 全新环境 `ssh_install` 生成 ed25519 密钥对并返回公钥与 SHA256 指纹
- [x] `ssh_install {key_type:"rsa"}` 能生成 RSA 3072 密钥对并被 `ssh.ParsePrivateKey` 读回
- [x] 人工命令执行一次后 `ssh_install {verify_only:true}` 返回 `verified:true, method:'already'`
- [x] 全流程日志/返回值/异常中搜不到密码与私钥内容

**W5 · 交付**
- [x] `.mcp.json.example` 用绝对路径的二进制可直接起服务
- [x] `stdout` 全程只有协议帧（`tests/stdout_purity_test.go` 管道抓取验证，stderr 零字节）
- [ ] 交叉编译产物在目标板卡上直接运行（`linux/arm64` 与 `linux/armv7` 各验证一次）
- [ ] 老旧 sshd（OpenSSH 7.2 类）设备能通过 `legacy_compat=true` 连上
- [x] 依赖树只有 `go-sdk` + `x/crypto` + `cobra`；源码中不存在自建协议层（**G7 守卫**）
- [x] `README.md` 含工具表、`ssh_install` 首次配对步骤、回滚说明、协议代际说明

**W6 · SSH config 主机别名（v0.3.0）**
- [x] `ssh_hosts` 列出 `~/.ssh/config` 里的别名及地址/用户/端口/私钥
- [x] `ssh_start {host:"dev"}` 解析为实际目标 `pi@172.16.40.125:22`，`alias` 与 `resolved_from` 正确回显
- [x] 两个不同别名的会话状态互不影响
- [x] ssh config 文件缺失时 `ssh_hosts` 返回 0 条且 `ok=true`，主路径不受影响
- [x] dev 真机：业务层（`devcheck`）与协议层（`mcpcheck`）双层验收通过

**W7 · 命令行与常驻传输（v0.4.0）**
- [x] `ssh-mcp version` / `--short` 输出到 **stdout**，可被脚本捕获
- [x] MCP 协议层 `serverInfo.version` 与 CLI `version` 同源（`internal/version`），无漂移
- [x] `ssh-mcp token` 生成 43 字符 base64url token，文件权限 `0600`、父目录 `0700`
- [x] `token` 复用已有值；`--rotate` 产生新值且旧值立即失效
- [x] token 路径四级优先级正确（`--path` > 环境变量 > 配置文件 > 默认）
- [x] `serve --http` 无 token → `401`；错误 token → `401`；正确 token → `200`
- [x] `serve --http --daemon` 后台常驻正常，pid 文件只含 pid、日志独立成文件
- [x] `stop --pid-file ... --wait 10s` 优雅停止，进程确认退出
- [x] `stop` 幂等：进程已死但 pid 文件残留 → 清理文件并成功返回；pid 文件缺失 → 成功返回
- [x] Windows 探活走 Win32 API（`OpenProcess` + `GetExitCodeProcess`），不依赖本地化提示语
- [x] 不带子命令时默认走 stdio，与老用法兼容（`TestStdioServerHandshakeOverRealProcess` PASS）

---

## 10. 故障处置速查（现象 → 假设 → 排查 → 根因 → 修复 → 验证）

| 现象 | 假设 | 排查命令 / 动作 | 根因 | 修复 | 验证 |
|---|---|---|---|---|---|
| `ssh_start` 卡住后 `CONNECT_TIMEOUT` | 网络/host/port 不通 | `Test-NetConnection <host> -Port 22`（Windows） | 目标 sshd 未起或防火墙 | 起 sshd / 放通端口 | `ssh_start` 返回 `state=ready` |
| `AUTH_FAILED` | 公钥未装或被拒 | `ssh_install {verify_only:true}`；查远端 `~/.ssh/authorized_keys` 权限 | 免密未建立 / 权限非 600 | 跑 `ssh_install`，按返回 `manual_command` 执行一次 | `verified:true` 且 `ssh_exec "id"` 成功 |
| `HOST_KEY_REJECTED` | 目标机重装或 MITM | 比对 `ssh-keyscan -t ed25519 <host>` 指纹与返回的 `fingerprint_sha256` | 指纹变更 | **人工确认后**删除自有 known_hosts 对应行 | 重新 `ssh_start` 成功 |
| 老设备连不上，报算法协商失败 | sshd 版本老，只支持 `ssh-rsa` / `dh-group14-sha1` | `ssh -vvv <host>` 看 offered algorithms | 算法集不匹配 | `ssh_start {legacy_compat:true}` 或 `SSH_MCP_LEGACY_SSH=1` | 连接成功 |
| `ssh_exec` 偶发 `TRANSPORT_LOST` | 链路瞬断 / keepalive 超时 | `ssh_list` 看 `last_error`、`generation` | TCP 中断 | 同名 `ssh_start` 重建；必要时调大 `KeepaliveCountMax` | cwd/env 保留且命令成功 |
| 长命令 `rc=124` 但远端进程还在 | 本地 channel 超时只断本地 | 远端 `ps -ef \| grep <cmd>` | 未启用远端 timeout | 传 `enforce_timeout=true` 或改用后台任务 | 超时后远端无残留进程 |
| `ssh_close` 后会话仍出现在 `ssh_list` | tombstone 设计 | `ssh_list {include_closed:true}` | closed 记录按 `HistorySize` 保留 | 无需修复；`ssh_exec` 会得 `SESSION_CLOSED` | 确认不可复用 |
| MCP 客户端报协议解析错误 | 有代码写了 stdout | 重定向 stdout 到文件检查杂散行 | 违反 stdout 纯净约束 | 改走 stderr 日志 | 管道抓取 5 分钟无杂散输出 |
| 调用返回 `unexpected additional properties` | 传了未在 §5.6 声明的参数 | 比对 `tools/list` 的 `inputSchema` 与 §5.6 | 参数表与 struct 不一致 | 补 struct 字段或改参数名 | U12/U16 通过 |
| 进程退出时卡住不退出 | `time.Ticker` 未 `Stop` 或 goroutine 未退出 | `pprof goroutine` 看残留 | reaper 未随 `Shutdown` 停止 | `Shutdown` 里 `Stop()` + 等 `WaitGroup` | `stdin` 关闭后进程立即退出 |
| 二进制在板卡上 `exec format error` | 架构不匹配 | `file ssh-mcp` 看 ELF 架构 | 编译成了 amd64 | 用对应 `GOARCH` 重新编译 | 板卡上 `./ssh-mcp --version` 正常 |
| `version` / `token` 输出抓不到 | cobra 默认写 stderr | `ssh-mcp version 2>/dev/null` 看有没有内容 | 根命令没 `SetOut(os.Stdout)` | 根命令显式 `root.SetOut(os.Stdout)` | `$(ssh-mcp version --short)` 返回版本号 |
| HTTP 接入返回 401 | token 不匹配 | `ssh-mcp token --show` 与请求头逐字符比对 | 客户端用的是旧 token / 带了 `Bearer ` 前缀外的格式 | `ssh-mcp token --rotate` 后更新客户端配置 | `curl` 带正确头返回 200 |
| `stop` 报「进程在 10s 内未退出」但进程已死 | 探活依赖本地化提示语 | `tasklist /FI "PID eq N"` 看 PID 是否还在 | 中文 Windows 上「没有运行」编码不匹配 | 改用 Win32 `OpenProcess` + `GetExitCodeProcess`，退出码 259 即存活 | `stop --wait` 输出「进程 N 已退出」 |
| `stop` 对已死的 daemon 报错 | 未区分「进程已退出」与「终止失败」 | 看 pid 文件是否残留、进程是否在 | 强杀（SIGKILL / `taskkill /F`）时 daemon 的 `defer` 清理不执行，pid 文件残留 | `stop` 先探活：进程已死则删 pid 文件并幂等返回成功 | 重复执行 `stop` 退出码恒为 0 |
| `stop` 对存活的 daemon 误报「已不在运行」 | 探活把存活进程判成已死 | `tasklist /FI "PID eq N"` 手动核对 | 探活实现误判，导致跳过真正的终止 | 探活改为 Win32 退出码判定 | `stop --wait` 后端口释放 |
| daemon 在父进程退出后一起消失 | 父进程身处 Job Object | 看父进程是否在 IDE / CI runner 内 | 只用 `CREATE_NEW_PROCESS_GROUP` 不足以脱离作业对象 | 附加 `CREATE_BREAKAWAY_FROM_JOB`，失败降级重试 | 父进程退出后 daemon 仍在、端口仍监听 |
| `stop` 报「pid 文件内容不合法」 | pid 文件被日志污染 | `head -1 <pid-file>` | 日志与 pid 写了同一个文件 | 日志独立成 `ssh-mcp.log`；解析只取首行 | pid 文件内容是纯数字 |
| 后台进程起不来，报 `executable file not found in %PATH` | daemon 重新拉起自身时路径被 shell 改写 | 打印实际 `os.Executable()` 路径 | Git Bash 把 `/tmp/x` 换成 Windows 形式，与编译输出不一致 | 用原生 Windows 路径构建与运行 | `serve --daemon` 正常返回 pid |
| `serve --daemon` 后端口仍被占用 | 旧进程没退干净 | `netstat -ano \| findstr :8080` | 上一次 daemon 没 stop | `ssh-mcp stop --pid-file ... --wait 10s` | 端口处于 `TIME_WAIT` 而非 `LISTENING` |

---

## 11. 实现任务拆分（可认领）

| 模块 | 文件 | 依赖 | 个人舞台 / 可发挥点 | 状态 |
|---|---|---|---|---|
| M1 骨架 | `go.mod` / `cmd/ssh-mcp/main.go` | — | 退出钩子、panic 兜底、stdio 单读者约束 | ✅ 已完成 |
| M2 框架装配 | `internal/mcp/framework.go` / `internal/contracts/types.go` | M1 | `AddTool` 泛型封装、错误边界 | ✅ 已完成 |
| M3 配置 | `internal/config/config.go` | M1 | `config.env` 解析器、`${VAR}` 展开 | ✅ 已完成（`config.env.example` 待补） |
| M4 日志 | `internal/logx/log.go` | M1 | stderr 强制、结构化字段、stdout 守卫 | ✅ 已完成 |
| M5 传输 | `internal/sshx/transport.go` / `known_hosts.go` / `algo.go` | M2, M3 | host key 策略、老设备算法兼容、keepalive | ✅ 已完成 |
| M6 会话 | `internal/session/session.go` | M5 | 状态机 / singleflight / reaper / 隔离验收 | ✅ 已完成 |
| M7 免密 | `internal/install/install.go` | M3, M5 | ed25519 + RSA 生成、公钥分发、双路径引导 | ✅ 已完成 |
| M8 工具层 | `internal/tools/*.go` | M6, M7 | Handler 与 SDK 解耦、description 信息密度、hint 可操作性 | ✅ 已完成（含 `resolve.go` / `hosts.go`） |
| M9 别名解析 | `internal/sshconfig/sshconfig.go` | M3 | OpenSSH 语义对齐、两处刻意差异 | ✅ 已完成 |
| M10 测试 | `code/tests/*.go` | 全部 | mock SSH 服务端、InMemory 端到端、真实 stdio 子进程、stdout 纯净旁路 tap | ✅ 已完成（7 个测试文件） |
| M11 验收工具 | `cmd/devcheck/` / `cmd/devcheck/mcpcheck/` | 全部 | 业务层 + 协议层真机验收 | ✅ 已完成 |
| M12 交付物 | `build.sh` / `build.cmd` / `.mcp.json.example` / `README.md` | M1 | 多架构交叉编译、分发包、示例配置、文档 | ✅ 已完成（v0.5.0 收敛到根目录双入口） |
| M13 CLI | `internal/cli/*.go` / `internal/version/version.go` | M1, M2 | cobra 命令树、版本号单一来源、token 生成与轮换 | ✅ 已完成（v0.4.0） |
| M14 常驻传输 | `internal/cli/serve_cmd.go` / `stop_cmd.go` | M13 | Streamable HTTP + Bearer 鉴权 + 跨平台 daemon/stop | ✅ 已完成（v0.4.0） |

---

## 12. 待确认项（默认按「采纳」执行，评审可一句话改）

| # | 决策点 | 默认采纳 | 备选（改动影响） |
|---|---|---|---|
| Q1 | 是否保留查询工具 `ssh_list` / `ssh_hosts` | 保留 | 严格 4 工具 → 改为 `ssh_start { list_only:true }`，仅影响 `tools/list.go` 与 `tools/start.go` |
| Q2 | 是否需要 `cd` 自动跟踪（`track_cwd`） | 默认关闭，显式 `cwd` 参数维护状态 | 开启 → `exec` 结果追加 marker 回显 `$PWD` 并解析，需处理 stdout 污染与命令输出伪造 marker |
| Q3 | 是否实现 Linux `ControlMaster` 复用 | 本期不实现，保留 `Transport` 接口 | 实现 → 需外部 `ssh` 二进制与 socket 管理，Windows 端不可用，收益低 |
| Q4 | 默认 `idle_ttl_s` / `max_sessions` | 1800 / 16 | 按板卡资源可下调，均为配置项，无需改代码 |
| Q5 | 默认密钥类型 | `ed25519` | 目标板卡 sshd 版本 < 6.5 时需 `rsa`；可用 `SSH_MCP_DEFAULT_KEY_TYPE` 全局改或 `ssh_install {key_type}` 单次改 |
| Q6 | 是否默认开启 `legacy_compat` | 默认 `false`，按需开启 | 默认开启 → 对现代设备无实质影响，但会启用 SHA-1 类算法，安全审计可能不接受 |
| Q7 | HTTP 常驻模式是否默认开启 | 显式 `serve` 默认**关闭**、走 stdio；仅「无参数 + 控制台启动（双击）」自动切 HTTP | 无条件默认开 → 与「MCP 客户端拉起子进程」冲突，且暴露 SSH 执行面；管道拉起一律 stdio |
| Q8 | HTTP 鉴权方式 | 预共享 Bearer token（`~/.config/ssh-mcp/token`） | 换 OAuth 2.1 动态注册 → 需引入授权服务器，改动量大；token 方案对局域网够用 |
| Q9 | HTTP 默认监听地址 | `127.0.0.1:8080` | 改 `0.0.0.0` → 局域网可达，但暴露面变大，必须显式 `--addr` 才放行 |

> 框架选型本身已按评审意见锁定「官方成熟框架」并采纳 `go-sdk v1.8.0`，
> 不在待确认范围。若改用社区 `mark3labs/mcp-go`，需同步复核其对 2026-07-28 规范、
> stdio 传输与泛型 Schema 推断的支持，并重新评估 §7.6 的代际策略。

---

## 附录 A · 命名对照速查

| 参考项目 | 本项目 |
|---|---|
| `arm_debug_start` / `arm_debug_end` / `arm_session_list` | `ssh_start` / `ssh_close` / `ssh_list` |
| `arm_exec` | `ssh_exec` |
| `arm_env_check` 的 SSH 连通性片段 | `ssh_install {verify_only:true}` |
| `DebugSession.describe()` | `session.Session.Describe()` → `Info` |
| `SessionStore.close()` → `released[]` | `Store.Close()` → `CloseReport.Released[]` |
| `SshTransport.namespace` | `sshx.Transport.Namespace()`（= SessionID，隔离锚点） |
| `CommandResult(rc, stdout, stderr, ok)` | `sshx.ExecResult`（`session.CommandResult` 为其别名） |
| `SshError(message, hint)` / `ToolError` | `mcperrors.Error{Code, Message, Hint, Detail}` |
| `p.tool_result(text, structured=...)` | 强类型 `Out` → SDK 自动填 `StructuredContent` + 文本块 |
| `p.obj_schema / string_prop / ...` | `internal/mcp/types.go` 的 struct + `jsonschema` tag（SDK 自动推断） |
| `server.py::ToolRegistry` / `_call_tool` | SDK `mcp.AddTool` + `framework.go` 错误边界（**零实现**） |
| `protocol.py` | SDK（**零实现**） |
| `stdio_mode.py` | SDK `mcp.StdioTransport`（**零实现**） |
| `config.env` 大写键 | `SSH_MCP_*` 环境变量 + `config/config.env` |
| `asyncio.Lock`（会话内串行） | `sync.Mutex`（`Session.execMu`） |
| `asyncio.create_task`（并发请求） | `goroutine` + `sync.WaitGroup` |

> 参考项目因「Python 标准库、离线部署」必须自研协议层；本项目由官方 Go SDK 提供，
> 同等功能零实现。命名对照保留业务语义，协议层条目刻意标为「零实现」。

## 附录 B · 术语

- **active 会话**：`State ∈ {starting, ready, busy, dead}` 且仍在 `active` map 中的记录。
- **tombstone**：`closed` 状态的历史记录，仅供查询，不可复用，受 `HistorySize` 上限约束。
- **generation**：同一会话 id 下 transport 的重建代数，用于区分「逻辑会话」与「物理连接」。
- **singleflight**：同名并发创建合并为一次连接，避免重复会话。
- **namespace**：传输实例所属会话 id，来自参考项目 `SshTransport.namespace`，本项目作为隔离锚点。
- **server-minted handle**：2026-07-28 规范（SEP-2567）推荐的跨调用状态载体 —— 服务端生成、
  作为普通工具参数传回。本项目 `ssh_start` 返回的 `session` id 即是一例。
- **modern / legacy era**：2026-07-28 起的无状态协议 / 2025-11-25 及更早的握手式协议；
  官方 Go SDK 支持多版本并自动协商，见 §7.6。
- **Handler**：`internal/tools/` 下导出的纯业务函数 `Handler[In,Out]`，不 import SDK；
  由 `framework.go` 包成闭包后交给 `mcp.AddTool`。
- **legacy_compat**：为老旧 sshd 显式开启 `ssh-rsa` / `diffie-hellman-group14-sha1` /
  `hmac-sha1` / `aes128-ctr` 等兼容算法的开关，见 D8。
- **InMemory transport**：SDK 提供的进程内双向管道（`mcp.NewInMemoryTransports()`），
  用于不拉起子进程的端到端测试。
- **Streamable HTTP**：MCP 的 HTTP 传输形态，客户端用 POST 送 JSON-RPC，
  服务端用 SSE 回推。本项目用它实现**常驻进程**模式，见 §7.7.4。
- **daemon 化**：父进程 exec 子进程后立刻返回，子进程脱离终端继续运行；
  用 pid 文件管理生命周期，见 §7.7.4。
- **Bearer token**：`<token>` 形式的预共享凭据，通过 `Authorization: Bearer <token>` 头传递；
  本项目 HTTP 模式的唯一鉴权手段，见 §7.7.3。
- **恒定时间比较**：`crypto/subtle.ConstantTimeCompare`，比较耗时与内容无关，
  避免通过响应时间逐字节猜测凭据。
