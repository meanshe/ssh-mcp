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
ssh-mcp 1.0.0
  commit:     abc1234
  build_time: 2026-12-16T08:00:00Z
  go:         go1.26.8
  platform:   linux/arm64

$ ssh-mcp version --short
1.0.0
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

### Windows 双击运行

直接双击 `bin\ssh-mcp.exe` 即可启动 HTTP 服务。程序按 stdin/stdout 是否为控制台自动分流：

| 启动方式 | stdin/stdout | 行为 |
|---|---|---|
| 双击 exe / 终端直接敲 `ssh-mcp` | 控制台字符设备 | 以 `http://127.0.0.1:8080` 常驻，屏幕打印 token 与可直接复制的 MCP 配置 |
| MCP 客户端拉起（`args: ["serve"]`） | 匿名管道 | stdio 模式，协议通道纯净 |
| stdout 重定向到文件 | 普通文件 | stdio 模式，不污染重定向内容 |

双击窗口打印的接入配置与 `.mcp.json.http.example` 一致，复制进 MCP 客户端即可连接；按 Ctrl+C 或关闭窗口停止服务。显式指定 `serve` 子命令始终按参数走对应模式，不受自动分流影响。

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
**会话生命周期（6 个）**

| 工具 | 作用 | 关键参数 |
|---|---|---|
| `ssh_start` | 创建或复用 SSH 会话 | `host`（IP **或 `~/.ssh/config` 里的 Host 别名**）、`name`、`user`、`port`、`cwd`、`env`、`on_exists` |
| `ssh_exec` | 在会话内执行命令 | `session`、`command`、`cwd`、`timeoutMs`、`timeout_s`、`enforce_timeout`、`root` |
| `ssh_close` | 关闭一个或全部会话 | `session` / `all`、`force` |
| `ssh_list` | 列出会话与状态 | `include_closed`、`limit` |
| `ssh_hosts` | 列出 ssh config 里的主机别名 | `query` |
| `ssh_install` | 构建 SSH 免密登录 | `host`、`key_type`、`key_path`、`verify_only` |

**远程开发能力（11 个）**

| 工具 | 作用 | 关键参数 |
|---|---|---|
| `ssh_kill` | 强制关闭会话，关闭前尽力 SIGHUP 远端进程组 | `session` / `all`；返回 `remote_signaled` 表明 SIGHUP 是否送达 |
| `ssh_ls` | 列举远端目录 | `session`、`path`、`all`、`recursive`、`max_entries` |
| `ssh_cat` | 读取远端文件 | `session`、`path`、`max_bytes`、`line_number` |
| `ssh_write` | 写入远端文件（stdin 流式传输） | `session`、`path`、`content`、`append`、`make_dirs` |
| `ssh_grep` | 搜索远端文件内容 | `session`、`pattern`、`path`、`fixed`、`ignore_case`、`max_matches` |
| `ssh_glob` | 按 glob 查找远端文件 | `session`、`pattern`、`path`、`max_matches` |
| `ssh_mkdir` | 创建远端目录 | `session`、`path`、`parents` |
| `ssh_delete` | 删除远端文件或目录 | `session`、`path`、`recurse`、`force` |
| `ssh_move` | 移动 / 重命名 | `session`、`source`、`dest`、`overwrite` |
| `ssh_sync` | 远端同步到本地镜像（整树） | `session`、`paths`、`exclude`、`local`、`delete`、`max_bytes` |
| `ssh_push` | 本地镜像推回远端 | `session`、`paths`、`exclude`、`local`、`remote`、`max_bytes` |

`ssh_exec` 的超时语义：默认 120 秒本地等待预算；`timeoutMs` 可放宽，显式传 `0` 禁用本地上限（只受调用方 ctx 约束）。超时或按停止键取消时会关闭通道并向远端进程组发 `SIGHUP`，返回 `timed_out=true` 与 `killed`（信号是否送达）。

`ssh_sync` 默认不删除镜像独有文件（需 `delete=true`）；体积超限整体拒绝，不做部分传输。`ssh_push` 自动排除 `.remote-ssh.json` 与占位 `README.md`。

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

唯一入口在仓库根目录，产物统一输出到根目录 `dist/`：

```bash
./build.sh           # all：vet + test + 当前平台二进制 + 全平台分发包
./build.sh dev       # 只构建当前平台二进制（快速迭代）
./build.sh deploy    # 全平台交叉编译 + Unix 风格分发包 + 独立 .sha256
./build.sh clean     # 删除 dist/

# Windows 用 build.cmd，指令一致
build.cmd dev
```

版本号从 `internal/version/version.go` 单一来源读取，无需在脚本里指定。
`dev` 产出当前平台二进制 `dist/ssh-mcp`（Windows 为 `dist/ssh-mcp.exe`）；
`deploy` 只在 `dist/packages/` 留下归档与哈希，不保留交叉编译裸二进制或暂存目录。

分发包命名：`<产品>-<版本><阶段>-<OS>-<架构>[-<语言标签>].<扩展名>`，由环境变量控制：

- `STAGE=alpha|beta|rc|final`（默认 `final`，正式版无标记）、`STAGE_NUM=1..n` 可选，`final` 不加标记
- `LOCALE` 默认不设置：不带语言标记即表示默认中文；非中文构建设为 Unicode CLDR 下划线形式（`en_US`、`zh_Hans_CN` / `zh_Hant_TW` 可区分简繁）；`LOCALE=none` 同样省略

示例：`ssh-mcp-1.0.0-linux-arm64.tar.gz`（正式版，默认中文）、`ssh-mcp-1.0.0-rc2-linux-arm64-en_US.tar.gz`（候选版）。
`-` 切顶层字段，`_` 只在语言字段内切 language/script/REGION，便于动态解析；
BCP 47 的 `zh-Hans-CN` 因含 `-` 会与字段分隔符冲突，脚本拒绝该写法。

归档目录布局：

```
bin/ssh-mcp            可执行文件（Windows 为 bin/ssh-mcp.exe，无 OS/arch 后缀）
etc/ssh_mcp/           MCP 配置示例
man/ssh-mcp.1          手册页
lib/                   运行库占位
includes/              头文件占位
var/logs/              日志目录占位
README.md  LICENSE     文档
```

架构仍覆盖 `linux/amd64`、`linux/arm64`、`linux/armv5`、`linux/armv7`、`windows/amd64`。
32 位 ARM 提供 `armv5` 与 `armv7` 两个版本：老板卡用 `armv5`，
用 `armv7` 在 ARMv5 硬件上会 `Illegal instruction`。

每个归档旁有同名 `.sha256` 文件，下载方用 `sha256sum -c <归档>.sha256` 校验。

### 2. 部署到板卡

```bash
# 从仓库根目录执行：取归档内 bin/ssh-mcp，无 OS/arch 后缀
tar -xzOf dist/packages/ssh-mcp-<版本>-rc-linux-arm64.tar.gz ./bin/ssh-mcp \
  | ssh root@172.16.40.125 'cat > /opt/ssh-mcp/ssh-mcp'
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
./build.sh              # all：vet + test 后再构建
cd code && go test -race ./...   # 单独跑竞态检测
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
| 长命令触发 `timed_out=true` | 默认会向远端进程组发 `SIGHUP`；检查 `killed` 字段，为 false 说明信号未送达，可用 `ssh_kill` 兜底 |
| 板卡上 `exec format error` | 架构不匹配，重新用对应 `GOARCH` 编译 |

完整排查表见 `../docs/spec.md` §10。

---

## 安全边界

- 密码不进工具参数、不进日志、不进返回值、不落盘。
- 私钥只在 `Connect()` 内读取，不作为会话字段长期持有。
- `ssh_exec` 的输出按调用返回，**不写入全局日志**。
- `stdout` 由 MCP SDK 独占，项目代码只往 stderr 写日志。
