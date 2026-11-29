// Package config 负责配置加载。
//
// 优先级：进程环境变量 > config.env 文件 > 内置默认值。
package config

import (
	"bufio"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config 是全部运行期配置。
type Config struct {
	DefaultUser       string        // SSH_MCP_DEFAULT_USER，默认当前 OS 用户名
	DefaultPort       int           // 22
	IdentityFile      string        // ~/.ssh/id_ed25519_ssh_mcp
	KnownHostsFile    string        // ~/.ssh/ssh_mcp_known_hosts
	SSHConfigFile     string        // ~/.ssh/config，用于解析主机别名
	ConnectTimeout    time.Duration // 15s
	ExecTimeout       time.Duration // 120s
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

	// MaxSyncBytes 是单次同步/回推允许传输的最大总字节数。
	// 0 表示不限制。超限时整体拒绝，不做部分传输。
	MaxSyncBytes int64

	// SyncExclude 是同步/回推默认排除的路径模式（glob，按路径匹配）。
	SyncExclude []string

	// LocalRoot 是本地镜像的根目录，所有 ssh_sync / ssh_push 的本地路径
	// 都必须落在这个目录内，防止越界读写任意本地文件。
	LocalRoot string

	// BootstrapPasswordEnv 是读取一次性引导密码的环境变量名。
	BootstrapPasswordEnv string
}

// 默认值。
const (
	defaultPort            = 22
	defaultConnectTimeout  = 15
	defaultExecTimeout     = 120
	defaultSessionTTL      = 1800
	defaultMaxLifetime     = 14400
	defaultMaxSessions     = 16
	defaultReaperInterval  = 15
	defaultMaxOutputBytes  = 1048576
	defaultKeepalive       = 15
	defaultKeepaliveCount  = 3
	defaultReconnect       = 1
	defaultCloseGraceMS    = 2000
	defaultStrictHostKey   = "accept-new"
	defaultLogLevel        = "info"
	defaultHistorySize     = 20
	defaultKeyType         = "ed25519"
	defaultMaxSyncBytes    = int64(256 * 1024 * 1024)
	defaultIdentityFile    = "~/.ssh/id_ed25519_ssh_mcp"
	defaultKnownHostsFile  = "~/.ssh/ssh_mcp_known_hosts"
	defaultSSHConfigFile   = "~/.ssh/config"
	bootstrapPasswordEnvID = "SSH_MCP_BOOTSTRAP_PASSWORD"

	// defaultSyncExclude 是同步与回推的默认排除模式。
	// .remote-ssh.json 是插件自身的工作区标记，README.md 是占位文件，
	// 两者都不应参与镜像，避免把元数据同步到目标机。
	defaultSyncExclude = ".git/**,.remote-ssh.json,**/.remote-ssh.json,README.md,**/README.md"
)

// Load 按 env > config.env > 默认值 的优先级加载配置。
// path 为空时依次尝试 ./config/config.env 与 ~/.config/ssh-mcp/config.env。
func Load(path string) (*Config, error) {
	fileVals, err := loadFile(path)
	if err != nil {
		return nil, err
	}

	c := &Config{
		DefaultUser:          defaultUser(),
		DefaultPort:          defaultPort,
		IdentityFile:         defaultIdentityFile,
		KnownHostsFile:       defaultKnownHostsFile,
		SSHConfigFile:        defaultSSHConfigFile,
		ConnectTimeout:       defaultConnectTimeout * time.Second,
		ExecTimeout:          defaultExecTimeout * time.Second,
		SessionTTL:           defaultSessionTTL * time.Second,
		MaxLifetime:          defaultMaxLifetime * time.Second,
		MaxSessions:          defaultMaxSessions,
		ReaperInterval:       defaultReaperInterval * time.Second,
		MaxOutputBytes:       defaultMaxOutputBytes,
		KeepaliveInterval:    defaultKeepalive * time.Second,
		KeepaliveCountMax:    defaultKeepaliveCount,
		ReconnectAttempts:    defaultReconnect,
		CloseGrace:           defaultCloseGraceMS * time.Millisecond,
		StrictHostKey:        defaultStrictHostKey,
		LogLevel:             defaultLogLevel,
		HistorySize:          defaultHistorySize,
		DefaultKeyType:       defaultKeyType,
		BootstrapPasswordEnv: bootstrapPasswordEnvID,
		MaxSyncBytes:         defaultMaxSyncBytes,
		SyncExclude:          splitList(defaultSyncExclude),
		LocalRoot:            defaultLocalRoot(),
	}

	// 字节数：支持纯数字或 10M / 512K / 1G 形式。
	bytesVal := func(key, env string, dst *int64) error {
		raw, ok := os.LookupEnv(env)
		if !ok {
			if v, ok := fileVals[key]; ok {
				raw = v
			} else {
				return nil
			}
		}
		n, err := ParseBytes(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("配置 %s=%q 不是合法字节数", key, raw)
		}
		*dst = n
		return nil
	}

	// 取值辅助：文件值优先作为 base，环境变量覆盖。
	syncExcludeRaw := ""
	str := func(key, env string, dst *string) {
		if v, ok := os.LookupEnv(env); ok {
			*dst = v
			return
		}
		if v, ok := fileVals[key]; ok {
			*dst = v
		}
	}
	num := func(key, env string, dst *int) error {
		raw, ok := os.LookupEnv(env)
		if !ok {
			if v, ok := fileVals[key]; ok {
				raw = v
			} else {
				return nil
			}
		}
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("配置 %s=%q 不是合法整数", key, raw)
		}
		*dst = n
		return nil
	}
	secs := func(key, env string, dst *time.Duration) error {
		raw, ok := os.LookupEnv(env)
		if !ok {
			if v, ok := fileVals[key]; ok {
				raw = v
			} else {
				return nil
			}
		}
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("配置 %s=%q 不是合法整数", key, raw)
		}
		*dst = time.Duration(n) * time.Second
		return nil
	}

	str("SSH_MCP_DEFAULT_USER", "SSH_MCP_DEFAULT_USER", &c.DefaultUser)
	str("SSH_MCP_IDENTITY_FILE", "SSH_MCP_IDENTITY_FILE", &c.IdentityFile)
	str("SSH_MCP_KNOWN_HOSTS_FILE", "SSH_MCP_KNOWN_HOSTS_FILE", &c.KnownHostsFile)
	str("SSH_MCP_SSH_CONFIG_FILE", "SSH_MCP_SSH_CONFIG_FILE", &c.SSHConfigFile)
	str("SSH_MCP_STRICT_HOST_KEY", "SSH_MCP_STRICT_HOST_KEY", &c.StrictHostKey)
	str("SSH_MCP_LOG_LEVEL", "SSH_MCP_LOG_LEVEL", &c.LogLevel)
	str("SSH_MCP_DEFAULT_KEY_TYPE", "SSH_MCP_DEFAULT_KEY_TYPE", &c.DefaultKeyType)
	str("SSH_MCP_LOCAL_ROOT", "SSH_MCP_LOCAL_ROOT", &c.LocalRoot)
	str("SSH_MCP_SYNC_EXCLUDE", "SSH_MCP_SYNC_EXCLUDE", &syncExcludeRaw)

	if err := num("SSH_MCP_DEFAULT_PORT", "SSH_MCP_DEFAULT_PORT", &c.DefaultPort); err != nil {
		return nil, err
	}
	if err := num("SSH_MCP_MAX_SESSIONS", "SSH_MCP_MAX_SESSIONS", &c.MaxSessions); err != nil {
		return nil, err
	}
	if err := num("SSH_MCP_MAX_OUTPUT_BYTES", "SSH_MCP_MAX_OUTPUT_BYTES", &c.MaxOutputBytes); err != nil {
		return nil, err
	}
	if err := num("SSH_MCP_KEEPALIVE_COUNT_MAX", "SSH_MCP_KEEPALIVE_COUNT_MAX", &c.KeepaliveCountMax); err != nil {
		return nil, err
	}
	if err := num("SSH_MCP_RECONNECT_ATTEMPTS", "SSH_MCP_RECONNECT_ATTEMPTS", &c.ReconnectAttempts); err != nil {
		return nil, err
	}
	if err := num("SSH_MCP_HISTORY_SIZE", "SSH_MCP_HISTORY_SIZE", &c.HistorySize); err != nil {
		return nil, err
	}
	if err := bytesVal("SSH_MCP_MAX_SYNC_BYTES", "SSH_MCP_MAX_SYNC_BYTES", &c.MaxSyncBytes); err != nil {
		return nil, err
	}
	if err := secs("SSH_MCP_CONNECT_TIMEOUT_S", "SSH_MCP_CONNECT_TIMEOUT_S", &c.ConnectTimeout); err != nil {
		return nil, err
	}
	if err := secs("SSH_MCP_EXEC_TIMEOUT_S", "SSH_MCP_EXEC_TIMEOUT_S", &c.ExecTimeout); err != nil {
		return nil, err
	}
	if err := secs("SSH_MCP_SESSION_TTL_S", "SSH_MCP_SESSION_TTL_S", &c.SessionTTL); err != nil {
		return nil, err
	}
	if err := secs("SSH_MCP_MAX_LIFETIME_S", "SSH_MCP_MAX_LIFETIME_S", &c.MaxLifetime); err != nil {
		return nil, err
	}
	if err := secs("SSH_MCP_REAPER_INTERVAL_S", "SSH_MCP_REAPER_INTERVAL_S", &c.ReaperInterval); err != nil {
		return nil, err
	}
	if err := secs("SSH_MCP_KEEPALIVE_INTERVAL_S", "SSH_MCP_KEEPALIVE_INTERVAL_S", &c.KeepaliveInterval); err != nil {
		return nil, err
	}
	if err := secs("SSH_MCP_CLOSE_GRACE_MS", "SSH_MCP_CLOSE_GRACE_MS", &c.CloseGrace); err != nil {
		return nil, err
	}

	// 布尔项单独处理：文件里 "true"/"1" 视为真。
	boolVal := func(key, env string, dst *bool) {
		raw, ok := os.LookupEnv(env)
		if !ok {
			if v, ok := fileVals[key]; ok {
				raw = v
			} else {
				return
			}
		}
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "1", "true", "yes", "on":
			*dst = true
		default:
			*dst = false
		}
	}
	boolVal("SSH_MCP_LEGACY_SSH", "SSH_MCP_LEGACY_SSH", &c.LegacyCompat)

	// 一次性引导密码：读取后立即从进程环境移除，绝不落盘、不进日志。
	if v, ok := os.LookupEnv(bootstrapPasswordEnvID); ok {
		c.BootstrapPassword = v
		os.Unsetenv(bootstrapPasswordEnvID)
	}

	c.IdentityFile = ExpandHome(c.IdentityFile)
	c.KnownHostsFile = ExpandHome(c.KnownHostsFile)
	c.SSHConfigFile = ExpandHome(c.SSHConfigFile)
	c.LocalRoot = ExpandHome(c.LocalRoot)
	if syncExcludeRaw != "" {
		c.SyncExclude = splitList(syncExcludeRaw)
	}
	return c, nil
}

// splitList 按逗号切分并去掉空白项。
func splitList(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// ParseBytes 解析字节数，支持 1024 / 10K / 512M / 1G 等形式。
// 纯数字按字节解析；带单位按 1024 进制解析。
func ParseBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("空字符串")
	}
	upper := strings.ToUpper(s)
	multiplier := int64(1)
	switch {
	case strings.HasSuffix(upper, "K"):
		multiplier = 1024
		upper = strings.TrimSuffix(upper, "K")
	case strings.HasSuffix(upper, "M"):
		multiplier = 1024 * 1024
		upper = strings.TrimSuffix(upper, "M")
	case strings.HasSuffix(upper, "G"):
		multiplier = 1024 * 1024 * 1024
		upper = strings.TrimSuffix(upper, "G")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(upper), 10, 64)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("不能为负数")
	}
	return n * multiplier, nil
}

// defaultLocalRoot 返回默认本地镜像根目录：~/.ssh-mcp/workspace。
func defaultLocalRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".ssh-mcp", "workspace")
	}
	return filepath.Join(home, ".ssh-mcp", "workspace")
}

// LookupFileValue 在配置候选文件里查找 key，返回其值与是否找到。
//
// 与 Load 的区别：不构造完整 Config，也不触碰一次性环境变量，
// 供 CLI 层读取少量与运行期无关的键（如 token 文件路径）。
// 找不到或文件解析失败时返回 ("", false) —— 配置不是必需项，不应因此让命令失败。
func LookupFileValue(path, key string) (string, bool) {
	vals, err := loadFile(path)
	if err != nil {
		return "", false
	}
	v, ok := vals[key]
	if !ok {
		return "", false
	}
	return v, true
}

// Redact 返回可安全写日志的配置快照。绝不包含密码。
func (c *Config) Redact() map[string]any {
	return map[string]any{
		"default_user":        c.DefaultUser,
		"default_port":        c.DefaultPort,
		"identity_file":       c.IdentityFile,
		"known_hosts_file":    c.KnownHostsFile,
		"ssh_config_file":     c.SSHConfigFile,
		"connect_timeout":     c.ConnectTimeout.String(),
		"exec_timeout":        c.ExecTimeout.String(),
		"session_ttl":         c.SessionTTL.String(),
		"max_lifetime":        c.MaxLifetime.String(),
		"max_sessions":        c.MaxSessions,
		"reaper_interval":     c.ReaperInterval.String(),
		"max_output_bytes":    c.MaxOutputBytes,
		"keepalive_interval":  c.KeepaliveInterval.String(),
		"keepalive_count_max": c.KeepaliveCountMax,
		"reconnect_attempts":  c.ReconnectAttempts,
		"close_grace":         c.CloseGrace.String(),
		"strict_host_key":     c.StrictHostKey,
		"legacy_compat":       c.LegacyCompat,
		"log_level":           c.LogLevel,
		"history_size":        c.HistorySize,
		"default_key_type":    c.DefaultKeyType,
		"max_sync_bytes":      c.MaxSyncBytes,
		"sync_exclude":        c.SyncExclude,
		"local_root":          c.LocalRoot,
		// BootstrapPassword 刻意不出现在这里。
	}
}

// ExpandHome 把路径开头的 ~ 展开为用户主目录。
func ExpandHome(p string) string {
	if p == "" {
		return p
	}
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}

// defaultUser 返回当前 OS 用户名，失败时退化为 root。
// 优先读环境变量：Windows 的 user.Current().Username 会返回 "DOMAIN\user"，
// 直接用作 SSH 用户名会被远端拒绝。
func defaultUser() string {
	for _, k := range []string{"USER", "USERNAME", "LOGNAME"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			// 去掉可能的域前缀
			if i := strings.LastIndex(v, `\`); i >= 0 {
				v = v[i+1:]
			}
			return v
		}
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		if i := strings.LastIndex(u.Username, `\`); i >= 0 {
			return u.Username[i+1:]
		}
		return u.Username
	}
	return "root"
}

// loadFile 读取 shell 风格的 KEY="value" 配置文件。
// path 为空时按候选路径依次尝试；文件不存在不算错误。
func loadFile(path string) (map[string]string, error) {
	candidates := []string{}
	if path != "" {
		candidates = append(candidates, path)
	} else {
		candidates = append(candidates,
			filepath.Join("config", "config.env"),
			filepath.Join(".", "config.env"),
		)
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, filepath.Join(home, ".config", "ssh-mcp", "config.env"))
		}
	}

	for _, c := range candidates {
		vals, err := parseEnvFile(c)
		if err != nil {
			return nil, err
		}
		if vals != nil {
			return vals, nil
		}
	}
	return map[string]string{}, nil
}

// parseEnvFile 解析单个文件；文件不存在时返回 (nil, nil)。
func parseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("打开配置文件 %s: %w", path, err)
	}
	defer f.Close()

	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		raw = strings.TrimPrefix(raw, "export ")
		k, v, ok := strings.Cut(raw, "=")
		if !ok {
			return nil, fmt.Errorf("配置文件 %s 第 %d 行格式错误: %q", path, line, raw)
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		val = strings.Trim(val, `"'`)
		vals[key] = os.ExpandEnv(val)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("读取配置文件 %s: %w", path, err)
	}
	return vals, nil
}
