# ssh-mcp

基于会话的 SSH MCP Server。Go 实现，编译为**单文件静态二进制**，可直接 scp 到局域网板卡运行 —— 目标机不需要 Go / Python / Node 任何运行时。

- MCP 框架：官方 `github.com/modelcontextprotocol/go-sdk v1.8.0`
- SSH 实现：`golang.org/x/crypto/ssh v0.54.0`
- 命令行：`github.com/spf13/cobra v1.10.2`
- 传输：stdio（默认）/ Streamable HTTP（常驻，token 鉴权）
- 规范：[`../docs/spec.md`](../docs/spec.md)

---

## 命令行

```
ssh-mcp [命令] [参数]

  serve       启动 MCP 服务（常驻进程）
  token       生成 MCP 访问 token
  version     查看版本号
  stop        停止后台常驻的 ssh-mcp 进程
```

全局参数：`--config <路径>` 指定配置文件、`--log-level <级别>` 覆盖日志级别。

### `ssh-mcp version`

```bash
$ ssh-mcp version
ssh-mcp 0.4.0
  commit:     abc1234
  build_time: 2026-11-15T08:00:00Z
  go:         go1.26.8
  platform:   linux/arm64

$ ssh-mcp version --short
0.4.0
```

版本号、commit、构建时间由编译期 `-ldflags` 注入（见 `Makefile`），
与 MCP 协议层的 `serverInfo.version` 同一份来源，不会漂移。

### `ssh-mcp token`

生成 MCP HTTP 接入所需的访问 token（32 字节 `crypto/rand`，base64url 编码）。

```bash
$ ssh-mcp token
token: <YOUR_TOKEN>
路径:  ~/.config/ssh-mcp/token
用法: 在 MCP 客户端配置 Authorization: Bearer <token>

$ ssh-mcp token --show      # 只打印当前 token
$ ssh-mcp token --rotate    # 轮换，旧 token 立即失效
$ ssh-mcp token --path X    # 指定 token 文件路径
```

- token 文件权限 `0600`，父目录 `0700`。
- 默认行为是**复用**已有 token；不存在才生成 —— 客户端不必重新配置。
- `serve --http` 启动时若 token 不存在会**自动生成**，无需手工执行。

### `ssh-mcp serve`

两种传输模式：

```bash
# stdio（默认）：由 MCP 客户端拉起，客户端关闭 stdin 时进程退出
ssh-mcp serve

# Streamable HTTP：进程常驻，远程客户端按 URL 接入
ssh-mcp serve --http --addr 0.0.0.0:8080

# 后台常驻
ssh-mcp serve --http --daemon --addr 0.0.0.0:8080 --pid-file /var/run/ssh-mcp.pid
```

参数：

| 参数 | 默认 | 说明 |
|---|---|---|
| `--http` | 关 | 切换到 Streamable HTTP 传输 |
| `--addr` | `127.0.0.1:8080` | HTTP 监听地址 |
| `--token-file` | `~/.config/ssh-mcp/token` | token 文件路径 |
| `--pid-file` | 无 | 写进程 PID，便于外部管理 |
| `--log-file` | 同目录 `ssh-mcp.log` | 后台模式的日志落盘路径 |
| `--daemon` | 关 | 转入后台运行（仅 HTTP 模式） |
| `--no-auth` | 关 | 关闭 token 鉴权（**仅限隔离网络**） |
| `--session-timeout` | `0`（不回收） | HTTP 侧 MCP 会话空闲回收时间 |

### `ssh-mcp stop`

```bash
ssh-mcp stop --pid-file /var/run/ssh-mcp.pid --wait 10s
```

`--wait` 会等到进程真正退出再返回，避免紧接着重启时端口还没释放。

`stop` 是**幂等**的，重复执行不会失败：

| 场景 | 行为 |
|---|---|
| pid 文件不存在 | 打印「没有正在运行的进程」，退出码 0 |
| pid 文件残留、进程已死 | 删掉残留 pid 文件，退出码 0 |
| pid 文件内容非法 | 报错退出（内容损坏，不静默吞掉） |
| 进程存活 | 发终止信号；带 `--wait` 时轮询到进程消失，并清理 pid 文件 |

> 强杀场景（`SIGKILL` / OOM / `taskkill /F`）下 daemon 自身的清理钩子不会执行，
> pid 文件会残留。`stop` 会识别这种情况并把陈旧 pid 文件清掉。

### HTTP 模式接入

```bash
# 1. 拿 token
ssh-mcp token --show
# -> <YOUR_TOKEN>

# 2. 客户端配置
{
  "mcpServers": {
    "ssh": {
      "type": "http",
      "url": "http://172.16.40.125:8080",
      "headers": { "Authorization": "Bearer <YOUR_TOKEN>" }
    }
  }
}
```

鉴权失败返回 `401` + `WWW-Authenticate: Bearer realm="ssh-mcp"`。
也支持 `?token=<token>` 查询参数（部分客户端只能配 URL）。

> **安全提示**：HTTP 模式会暴露 SSH 执行能力。默认只监听 `127.0.0.1`；
> 要对外监听务必用 `--addr` 显式指定，并确认 token 未泄漏。
> `--no-auth` 只应在完全隔离的测试网络里使用。

---

## 工具一览

| 工具 | 作用 | 关键参数 |
|---|---|---|
| `ssh_start` | 创建或复用 SSH 会话 | `host`（IP **或 `~/.ssh/config` 里的 Host 别名**）、`name`、`user`、`port`、`cwd`、`env`、`on_exists` |
| `ssh_exec` | 在会话内执行命令 | `session`、`command`、`cwd`、`timeout_s`、`enforce_timeout`、`root` |
| `ssh_close` | 关闭一个或全部会话 | `session` / `all`、`force` |
| `ssh_list` | 列出会话与状态 | `include_closed`、`limit` |
| `ssh_hosts` | 列出 ssh config 里的主机别名 | `query` |
| `ssh_install` | 构建 SSH 免密登录 | `host`、`key_type`、`key_path`、`verify_only` |

### 会话状态机

```
starting → ready ⇄ busy
ready/busy → dead → ready（generation++，保留 cwd/env/name）
活动态 → closing → closed
```

- 同名会话默认复用（`on_exists: reuse`），也可选 `error` / `replace`。
- 断线后同名 `ssh_start` 会重建物理连接，沿用原 `cwd`/`env`/`name`，`generation` 递增。
- 空闲超过 `idle_ttl_s` 由 reaper 回收；超过 `max_lifetime_s` 强制关闭。
- 多会话之间 `cwd`、`env`、执行序列、输出缓冲、超时控制器**完全隔离**。

---

## 快速开始

### 1. 构建

```bash
cd code

# 当前平台
make build          # -> bin/ssh-mcp

# 多架构静态交叉编译
make dist           # -> dist/ssh-mcp-linux-{amd64,arm64,armv5,armv7}
# 或
./build.sh linux/arm64
```

产物与指令集版本的对应关系：

| 产物 | `GOARCH` / `GOARM` | 适用 |
|---|---|---|
| `ssh-mcp-linux-amd64` | `amd64` / — | x86 服务器 |
| `ssh-mcp-linux-arm64` | `arm64` / `v8.0` | 64 位 ARM 板卡 |
| `ssh-mcp-linux-armv5` | `arm` / `5` | 32 位 ARM 最低基线（指令集要求最低） |
| `ssh-mcp-linux-armv7` | `arm` / `7` | 32 位 ARM，Cortex-A7 及以上 |

> 32 位 ARM 提供 `armv5` 与 `armv7` 两个版本。老板卡用 `armv5`，
> 用 `armv7` 在 ARMv5 硬件上会 `Illegal instruction`。

### 2. 部署到板卡

```bash
scp dist/ssh-mcp-linux-arm64 root@172.16.40.125:/opt/ssh-mcp/ssh-mcp
ssh root@172.16.40.125 'chmod +x /opt/ssh-mcp/ssh-mcp'
```

目标机无任何依赖要求。

### 3. 免密登录（首次）

```bash
# 在客户端机器上，让 MCP 服务器能免密登录目标机
ssh-mcp 的 ssh_install 工具会自动：
#   1. 生成密钥对（默认 ed25519）
#   2. 尝试用 SSH_MCP_BOOTSTRAP_PASSWORD 自动分发公钥
#   3. 若没有密码环境变量，返回一条 manual_command，请人工执行一次
```

`manual_command` 执行完后，再调 `ssh_install {verify_only: true}` 验证。

> 密码**不作为工具参数**。只允许通过一次性环境变量 `SSH_MCP_BOOTSTRAP_PASSWORD` 传入，
> 读取后立即从进程环境移除，不落盘、不进日志、不进返回值。
> 验证成功后请从 MCP 配置里删掉这个变量。

### 4. 接入 MCP 客户端

复制 `.mcp.json.example` 并改成实际路径：

```json
{
  "mcpServers": {
    "ssh": {
      "command": "/opt/ssh-mcp/ssh-mcp",
      "args": ["serve"],
      "env": {
        "SSH_MCP_DEFAULT_USER": "pi",
        "SSH_MCP_SSH_CONFIG_FILE": "~/.ssh/config"
      }
    }
  }
}
```

> `command` 必须是**绝对路径** —— MCP 客户端以自身工作目录启动子进程，相对路径不生效。
> `args` 可以省略（不带子命令默认等价于 `serve`）。

HTTP 常驻模式的接入示例见 `.mcp.json.http.example`：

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

---

## 主机别名（`~/.ssh/config`）

在 `~/.ssh/config` 里配置多个主机别名，`ssh_start` / `ssh_install` 的 `host` 直接填别名：

```sshconfig
Host dev
    HostName 172.16.40.125
    User pi
    Port 22
    IdentityFile ~/.ssh/workbuddy_ops_ed25519

Host build
    HostName 172.16.40.126
    User root
```

之后：

```json
{"tool": "ssh_start", "arguments": {"host": "dev", "name": "d1"}}
```

返回：

```json
{
  "alias": "dev",
  "target": "pi@172.16.40.125:22",
  "resolved_from": "主机别名 \"dev\" → pi@172.16.40.125:22",
  "state": "ready",
  "created": true
}
```

先查有哪些别名：

```json
{"tool": "ssh_hosts", "arguments": {"query": "dev"}}
```

### 参数优先级

```
调用方显式参数 > ssh_config 中命中的 Host 别名 > 全局运行配置默认值
```

### 与 OpenSSH 的两处刻意差异

| 场景 | OpenSSH | ssh-mcp | 理由 |
|---|---|---|---|
| `Host *` 里的 `HostName` | 套用到任意主机 | **不采纳** | 避免「填 IP 直连被静默改道」 |
| 同一关键字多余参数 | 报错 | 宽松，取第一个 | 不因配置文件笔误让整次调用失败 |

`User` / `Port` / `IdentityFile` 仍从 `Host *` 与全局块正常继承。
`ssh_install` **不继承** `IdentityFile`（密钥路径由它自己管）。

---

## 配置

优先级：**进程环境变量 > `config/config.env` > 内置默认值**。

复制 `config/config.env.example` 为 `config/config.env` 后按需修改。

常用项：

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `SSH_MCP_DEFAULT_USER` | 当前 OS 用户名 | 默认登录用户名 |
| `SSH_MCP_DEFAULT_PORT` | 22 | 默认端口 |
| `SSH_MCP_IDENTITY_FILE` | `~/.ssh/id_ed25519_ssh_mcp` | 默认私钥 |
| `SSH_MCP_KNOWN_HOSTS_FILE` | `~/.ssh/ssh_mcp_known_hosts` | 自有指纹库，不污染系统 known_hosts |
| `SSH_MCP_SSH_CONFIG_FILE` | `~/.ssh/config` | 主机别名来源 |
| `SSH_MCP_CONNECT_TIMEOUT_S` | 15 | 连接超时 |
| `SSH_MCP_EXEC_TIMEOUT_S` | 60 | 单次执行超时 |
| `SSH_MCP_SESSION_TTL_S` | 1800 | 空闲回收时间 |
| `SSH_MCP_MAX_LIFETIME_S` | 14400 | 会话绝对上限 |
| `SSH_MCP_MAX_SESSIONS` | 16 | 最大活动会话数 |
| `SSH_MCP_MAX_OUTPUT_BYTES` | 1048576 | 单次输出上限 |
| `SSH_MCP_STRICT_HOST_KEY` | `accept-new` | `accept-new` / `strict` / `off` |
| `SSH_MCP_LEGACY_SSH` | `false` | 老旧 sshd 算法兼容 |
| `SSH_MCP_DEFAULT_KEY_TYPE` | `ed25519` | `ed25519` / `rsa` |
| `SSH_MCP_LOG_LEVEL` | `info` | 日志级别（全部写 stderr） |
| `SSH_MCP_BOOTSTRAP_PASSWORD` | 无 | 一次性引导密码，用后即焚 |
| `SSH_MCP_TOKEN_FILE` | `~/.config/ssh-mcp/token` | HTTP 接入 token 文件路径 |

---

## 老旧设备兼容

目标板卡的 sshd 版本不可控（OpenSSH 7.2 / Ubuntu 16.04 类）。
遇到算法协商失败时开启兼容模式：

```json
{"tool": "ssh_start", "arguments": {"host": "dev", "legacy_compat": true}}
```

或全局 `SSH_MCP_LEGACY_SSH=1`。

兼容矩阵见 `internal/sshx/algo.go`，涉及 `ssh-rsa` / `diffie-hellman-group14-sha1` / `hmac-sha1`。

---

## 错误语义

所有工具失败时返回 `ok:false` + 三个字段：

| 字段 | 含义 |
|---|---|
| `code` | 稳定错误码，如 `SESSION_NOT_FOUND`、`EXEC_TIMEOUT`、`AUTH_FAILED` |
| `message` | 事实描述 |
| `hint` | 可操作的修复建议 |

工具层**只报告事实，不做诊断归因**。超时是**正常结果**（`timed_out:true`，不是错误），
由调用方决定如何处置。

完整错误码表见 `../docs/spec.md` §8.1。

---

## 开发与测试

```bash
make vet      # go vet
make test     # go test ./...
make race     # go test -race ./...
make check    # vet + test（CI 门禁）
```

### 测试分层

| 层 | 文件 | 说明 |
|---|---|---|
| 单元 | `internal/*/[a-z]*_test.go` | 纯函数：解析、算法、错误映射、schema |
| CLI | `internal/cli/cli_test.go` | cobra 命令树、token 管理、HTTP 鉴权、daemon 生命周期、`stop` 幂等、进程存活探测 |
| 进程内端到端 | `tests/integration_test.go` | `sdk.NewInMemoryTransports()` |
| 真实 SSH | `tests/mockssh_test.go` | 本地 mock sshd，真协议真 session |
| 真实子进程 | `tests/stdio_test.go` | 真实编译产物 + 真实 stdio 帧 |
| stdout 纯净 | `tests/stdout_purity_test.go` | 旁路 tap 抓 stdout，逐行校验 JSON-RPC 帧 |
| 别名端到端 | `tests/sshconfig_test.go` | 临时 ssh config 全链路 |

stdout 纯净测试默认观察 20 秒，可拉长观察窗口：

```bash
SSH_MCP_STDOUT_SOAK=5m go test ./tests -run TestStdoutPurity -count=1 -timeout 600s
```

它会断言：stdout 抓到的每一行都是合法 JSON-RPC 帧，且 stderr **零字节**。

### 真机验收工具

```bash
# 业务层：直接调 Handler
go run ./cmd/devcheck -host dev

# 协议层：真实 MCP 客户端连真实服务端进程
go run ./cmd/devcheck/mcpcheck -host dev
```

两者都在**真实主机**上验证：`ssh_hosts` → `ssh_start` → `ssh_exec` → cwd 持久化
→ 同名复用 → 第二会话隔离 → `ssh_list` → `ssh_close`。

---

## 故障速查

| 现象 | 处理 |
|---|---|
| MCP 客户端握手超时 | 检查是否有第二个进程在读 stdin；stdio 只能有一个读者 |
| `unexpected additional properties` | 参数名与 schema 不符，`tools/list` 核对 |
| `HOST_KEY_REJECTED` | 目标机重装或 MITM，人工比对指纹后删 known_hosts 对应行 |
| `AUTH_FAILED` | 跑 `ssh_install`，或执行返回的 `manual_command` |
| 算法协商失败 | `legacy_compat: true` 或 `SSH_MCP_LEGACY_SSH=1` |
| 长命令 rc=124 但远端还在跑 | 本地超时只断通道；传 `enforce_timeout: true` 用远端 `timeout` 杀掉 |
| 板卡上 `exec format error` | 架构不匹配，重新用对应 `GOARCH` 编译 |

完整排查表见 `../docs/spec.md` §10。

---

## 安全边界

- 密码不进工具参数、不进日志、不进返回值、不落盘。
- 私钥只在 `Connect()` 内读取，不作为会话字段长期持有。
- `ssh_exec` 的输出按调用返回，**不写入全局日志**。
- `stdout` 由 MCP SDK 独占，项目代码只往 stderr 写日志。
