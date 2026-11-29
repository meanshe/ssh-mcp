// Package contracts 定义 17 个工具的输入输出契约。
//
// 本包只放 struct 定义与 json/jsonschema tag，不含业务逻辑，
// 也不 import MCP SDK —— 因此 internal/tools/ 与 internal/mcp/ 都能依赖它，
// 而两者之间不会形成循环依赖。
package contracts

import (
	"github.com/meanshe/ssh-mcp/internal/session"
)

// ---------------------------------------------------------------------------
// ssh_start
// ---------------------------------------------------------------------------

// StartInput 是 ssh_start 的入参。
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

// StartOutput 是 ssh_start 的出参。
type StartOutput struct {
	OK           bool     `json:"ok" jsonschema:"会话创建或复用是否成功"`
	Session      string   `json:"session" jsonschema:"会话 id"`
	Name         string   `json:"name" jsonschema:"会话名"`
	Target       string   `json:"target" jsonschema:"实际连接目标，格式 user@host:port"`
	State        string   `json:"state" jsonschema:"会话状态：starting / ready / busy / dead / closing / closed"`
	Created      bool     `json:"created" jsonschema:"是否为本次新建的物理连接"`
	Reused       bool     `json:"reused" jsonschema:"是否复用了已有会话"`
	Rebuilt      bool     `json:"rebuilt" jsonschema:"是否为断线后的重建"`
	Generation   int      `json:"generation" jsonschema:"连接代数，每次重建递增"`
	Cwd          string   `json:"cwd" jsonschema:"会话当前工作目录"`
	EnvKeys      []string `json:"env_keys,omitempty" jsonschema:"会话级环境变量的键列表"`
	Alias        string   `json:"alias,omitempty" jsonschema:"命中的 ~/.ssh/config 主机别名；直接用 IP 时为空"`
	ResolvedFrom string   `json:"resolved_from,omitempty" jsonschema:"别名解析说明，如 主机别名 \"dev\" → root@172.16.40.125:22"`
	Code         string   `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message      string   `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint         string   `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_exec
// ---------------------------------------------------------------------------

// ExecInput 是 ssh_exec 的入参。
type ExecInput struct {
	Session string            `json:"session" jsonschema:"会话 id 或名称，必填"`
	Command string            `json:"command" jsonschema:"要在远端执行的命令，必填"`
	Cwd     string            `json:"cwd,omitempty" jsonschema:"本次执行的工作目录，默认沿用会话当前目录"`
	Env     map[string]string `json:"env,omitempty" jsonschema:"本次执行追加的环境变量，键须为合法标识符"`

	// TimeoutMs 是本地等待预算（毫秒），三态语义：
	//   - 不传（nil）：使用配置默认值（默认 120000 毫秒）；
	//   - 正数：使用指定的毫秒数；
	//   - 显式 0：禁用本地等待上限，命令跑到底，只受调用方 ctx 约束。
	//
	// 必须用指针而不是 int：int 无法区分"未传"与"显式传 0"，
	// 而这两种情况在这里语义完全相反。
	TimeoutMs      *int  `json:"timeoutMs,omitempty" jsonschema:"本地等待预算毫秒数，默认 120000（120 秒）；显式传 0 表示禁用本地等待上限"`
	TimeoutS       int   `json:"timeout_s,omitempty" jsonschema:"已废弃：请改用 timeoutMs；仅在 timeoutMs 未传时生效"`
	MaxOutputBytes int   `json:"max_output_bytes,omitempty" jsonschema:"输出字节上限，默认 1048576"`
	EnforceTimeout bool  `json:"enforce_timeout,omitempty" jsonschema:"用远端 timeout 命令包裹，超时后杀掉远端进程（需要远端有 timeout）"`
	Root           bool  `json:"root,omitempty" jsonschema:"命令前置 sudo -n 执行；注意 sudo 默认重置环境，env 不保证透传"`
	PersistCwd     *bool `json:"persist_cwd,omitempty" jsonschema:"成功后把 cwd 写回会话状态，默认 true"`
}

// ExecOutput 是 ssh_exec 的出参。
type ExecOutput struct {
	OK          bool   `json:"ok" jsonschema:"命令是否成功执行，返回码为 0 且未超时"`
	Session     string `json:"session" jsonschema:"会话 id"`
	RC          int    `json:"rc" jsonschema:"远端退出码；本地超时为 124"`
	Command     string `json:"command" jsonschema:"实际在远端执行的脚本"`
	Stdout      string `json:"stdout" jsonschema:"标准输出"`
	Stderr      string `json:"stderr" jsonschema:"标准错误"`
	StdoutBytes int    `json:"stdout_bytes" jsonschema:"标准输出字节数"`
	StderrBytes int    `json:"stderr_bytes" jsonschema:"标准错误字节数"`
	DurationMs  int64  `json:"duration_ms" jsonschema:"执行耗时毫秒"`
	TimedOut    bool   `json:"timed_out" jsonschema:"是否触发本地执行超时"`
	Killed      bool   `json:"killed" jsonschema:"超时或取消时是否已向远端进程组发送 SIGHUP"`
	Truncated   bool   `json:"truncated" jsonschema:"输出是否因超过上限被截断"`
	Cwd         string `json:"cwd" jsonschema:"本次执行的工作目录"`
	Code        string `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message     string `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint        string `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_kill
// ---------------------------------------------------------------------------

// KillInput 是 ssh_kill 的入参。
type KillInput struct {
	Session string `json:"session,omitempty" jsonschema:"会话 id 或名称；与 all 二选一"`
	All     bool   `json:"all,omitempty" jsonschema:"是否强制关闭全部活动会话"`
}

// KillOutput 是 ssh_kill 的出参。
type KillOutput struct {
	OK             bool     `json:"ok" jsonschema:"操作是否成功"`
	Killed         []string `json:"killed" jsonschema:"本次强制关闭的会话 id 列表"`
	RemoteSignaled []string `json:"remote_signaled" jsonschema:"已成功向远端进程组发出 SIGHUP 的会话 id 列表"`
	NotFound       []string `json:"not_found" jsonschema:"未找到的会话名"`
	Code           string   `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message        string   `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint           string   `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_close
// ---------------------------------------------------------------------------

// CloseInput 是 ssh_close 的入参。
type CloseInput struct {
	Session string `json:"session,omitempty" jsonschema:"会话 id 或名称；与 all 二选一"`
	All     bool   `json:"all,omitempty" jsonschema:"是否关闭全部活动会话"`
	Force   bool   `json:"force,omitempty" jsonschema:"是否跳过关闭宽限期立即中止在途命令"`
}

// CloseOutput 是 ssh_close 的出参。
type CloseOutput struct {
	OK            bool                  `json:"ok" jsonschema:"关闭操作是否成功"`
	Closed        []session.CloseReport `json:"closed" jsonschema:"本次实际关闭的会话报告"`
	AlreadyClosed []string              `json:"already_closed" jsonschema:"本就处于已关闭状态的会话名"`
	NotFound      []string              `json:"not_found" jsonschema:"未找到的会话名"`
	Code          string                `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message       string                `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint          string                `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_list
// ---------------------------------------------------------------------------

// ListInput 是 ssh_list 的入参。
type ListInput struct {
	IncludeClosed bool `json:"include_closed,omitempty" jsonschema:"是否包含已关闭会话的历史记录"`
	Limit         int  `json:"limit,omitempty" jsonschema:"最多返回条数，默认 50"`
}

// ListOutput 是 ssh_list 的出参。
type ListOutput struct {
	OK             bool           `json:"ok" jsonschema:"查询是否成功"`
	Sessions       []session.Info `json:"sessions" jsonschema:"会话快照列表"`
	Total          int            `json:"total" jsonschema:"满足条件的会话总数（未截断前）"`
	Active         int            `json:"active" jsonschema:"当前活动会话数"`
	MaxSessions    int            `json:"max_sessions" jsonschema:"活动会话数上限"`
	ReaperInterval int            `json:"reaper_interval_s" jsonschema:"空闲回收扫描间隔秒数"`
	Code           string         `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message        string         `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint           string         `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_hosts
// ---------------------------------------------------------------------------

// HostsInput 是 ssh_hosts 的入参。
type HostsInput struct {
	// Query 是别名的模糊过滤串；为空时返回全部。
	Query string `json:"query,omitempty" jsonschema:"按别名过滤的关键字；为空则列出全部"`
}

// HostsEntry 是一个 Host 别名及其解析出的连接参数。
type HostsEntry struct {
	Alias        string `json:"alias" jsonschema:"主机别名，可直接作为 ssh_start 的 host"`
	HostName     string `json:"host_name" jsonschema:"别名对应的实际地址"`
	User         string `json:"user" jsonschema:"别名配置里的登录用户名"`
	Port         int    `json:"port" jsonschema:"别名配置里的端口"`
	IdentityFile string `json:"identity_file" jsonschema:"别名配置里的私钥路径"`
	HostKeyAlias string `json:"host_key_alias" jsonschema:"known_hosts 记录键别名，可能为空"`
	Source       string `json:"source" jsonschema:"条目所在的配置文件路径"`
}

// HostsOutput 是 ssh_hosts 的出参。
type HostsOutput struct {
	OK      bool         `json:"ok" jsonschema:"查询是否成功"`
	Hosts   []HostsEntry `json:"hosts" jsonschema:"主机别名列表"`
	Total   int          `json:"total" jsonschema:"返回的别名数量"`
	Config  string       `json:"config" jsonschema:"被解析的 ssh config 文件路径"`
	Code    string       `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message string       `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint    string       `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_install
// ---------------------------------------------------------------------------

// InstallInput 是 ssh_install 的入参。
type InstallInput struct {
	Host       string `json:"host" jsonschema:"目标主机 IP 或主机名，必填"`
	User       string `json:"user,omitempty" jsonschema:"登录用户名，默认取配置中的默认用户"`
	Port       int    `json:"port,omitempty" jsonschema:"SSH 端口，默认 22"`
	KeyPath    string `json:"key_path,omitempty" jsonschema:"密钥对存放路径，默认取配置"`
	KeyType    string `json:"key_type,omitempty" jsonschema:"密钥类型：ed25519 或 rsa；目标 sshd 版本较老时用 rsa，默认 ed25519"`
	Force      bool   `json:"force,omitempty" jsonschema:"是否覆盖已存在的密钥对；覆盖会作废旧公钥，慎用"`
	VerifyOnly bool   `json:"verify_only,omitempty" jsonschema:"只验证当前密钥是否已可用，不生成也不写远端"`

	// Password 显式声明为废弃字段：SDK 推断的 schema 默认 additionalProperties=false，
	// 若不声明，框架会在进入 handler 前直接拒绝整个调用。
	// 声明后由业务层给出明确提示，而不是一个含义不明的 schema 校验错误。
	Password string `json:"password,omitempty" jsonschema:"已废弃：请改用环境变量 SSH_MCP_BOOTSTRAP_PASSWORD，或按返回的 manual_command 人工执行一次"`
}

// InstallOutput 是 ssh_install 的出参。
type InstallOutput struct {
	OK                bool     `json:"ok" jsonschema:"安装流程是否成功完成"`
	KeyPath           string   `json:"key_path" jsonschema:"密钥对存放路径"`
	PublicKey         string   `json:"public_key" jsonschema:"公钥内容，可安全返回"`
	FingerprintSHA256 string   `json:"fingerprint_sha256" jsonschema:"公钥的 SHA256 指纹"`
	Installed         bool     `json:"installed" jsonschema:"公钥是否已写入目标机"`
	Verified          bool     `json:"verified" jsonschema:"密钥登录是否已验证可用"`
	Method            string   `json:"method" jsonschema:"安装方式：already / auto / manual_required"`
	ManualCommand     string   `json:"manual_command,omitempty" jsonschema:"需要人工在目标机执行的命令"`
	NextAction        string   `json:"next_action,omitempty" jsonschema:"建议的下一步动作"`
	Hints             []string `json:"hints,omitempty" jsonschema:"补充提示"`
	Code              string   `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message           string   `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint              string   `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}
