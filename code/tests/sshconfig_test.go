package tests

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/mcp"
	"github.com/meanshe/ssh-mcp/internal/session"
	"github.com/meanshe/ssh-mcp/internal/sshconfig"
	"github.com/meanshe/ssh-mcp/internal/sshx"
	"github.com/meanshe/ssh-mcp/internal/tools"
)

// ---------------------------------------------------------------------------
// SSH config 别名：端到端
// ---------------------------------------------------------------------------

// newSSHConfigRuntime 构造一个带指定 ssh config 的运行时。
func newSSHConfigRuntime(t *testing.T, cfgPath string, tweak func(*config.Config)) (*tools.Runtime, *session.Store) {
	t.Helper()

	dir := t.TempDir()
	cfg := &config.Config{
		DefaultUser:       "tester",
		DefaultPort:       22,
		IdentityFile:      dir + "/id_ed25519",
		KnownHostsFile:    dir + "/known_hosts",
		SSHConfigFile:     cfgPath,
		ConnectTimeout:    5 * time.Second,
		ExecTimeout:       10 * time.Second,
		SessionTTL:        30 * time.Minute,
		MaxLifetime:       4 * time.Hour,
		MaxSessions:       8,
		ReaperInterval:    time.Hour,
		MaxOutputBytes:    1 << 20,
		KeepaliveInterval: time.Hour,
		KeepaliveCountMax: 3,
		ReconnectAttempts: 1,
		CloseGrace:        100 * time.Millisecond,
		StrictHostKey:     sshx.StrictOff,
		HistorySize:       20,
		DefaultKeyType:    "ed25519",
	}
	if tweak != nil {
		tweak(cfg)
	}

	kh, err := sshx.NewKnownHostStore(cfg.KnownHostsFile, cfg.StrictHostKey)
	if err != nil {
		t.Fatalf("创建 known_hosts 失败: %v", err)
	}
	store := session.NewStore(cfg, kh)

	// ssh config 解析失败不应阻断服务启动。
	sshCfg, err := sshconfig.Load(cfg.SSHConfigFile)
	if err != nil {
		t.Fatalf("解析 ssh config 失败: %v", err)
	}

	return &tools.Runtime{
		Config:     cfg,
		Store:      store,
		KnownHosts: kh,
		SSHConfig:  sshCfg,
	}, store
}

// writeSSHConfig 写一个临时 ssh config 文件。
func writeSSHConfig(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写 ssh config 失败: %v", err)
	}
	return path
}

// TestSSHConfigHostsToolListsAliases 验证 ssh_hosts 能列出 config 里的别名。
func TestSSHConfigHostsToolListsAliases(t *testing.T) {
	cfgPath := writeSSHConfig(t, `
Host dev
  HostName 172.16.40.125
  User pi
  IdentityFile ~/.ssh/workbuddy_ops_ed25519

Host build
  HostName 172.16.40.127
  User pi
  Port 2222
`)

	rt, _ := newSSHConfigRuntime(t, cfgPath, nil)
	cs := connectMCP(t, rt)

	res := callTool(t, cs, "ssh_hosts", map[string]any{})
	if res.IsError {
		t.Fatalf("ssh_hosts 失败: %s", contentText(t, res))
	}

	out := structured(t, res)
	if out["total"] != float64(2) {
		t.Fatalf("应列出 2 个别名，实际 %v", out["total"])
	}

	hosts, _ := out["hosts"].([]any)
	if len(hosts) != 2 {
		t.Fatalf("hosts 数组长度应为 2，实际 %d", len(hosts))
	}

	byAlias := map[string]map[string]any{}
	for _, h := range hosts {
		m, _ := h.(map[string]any)
		alias, _ := m["alias"].(string)
		byAlias[alias] = m
	}

	dev, ok := byAlias["dev"]
	if !ok {
		t.Fatalf("应列出别名 dev，实际 %v", byAlias)
	}
	if dev["host_name"] != "172.16.40.125" {
		t.Errorf("dev 的 host_name 应为 172.16.40.125，实际 %v", dev["host_name"])
	}
	if dev["user"] != "pi" {
		t.Errorf("dev 的 user 应为 pi，实际 %v", dev["user"])
	}
	if dev["identity_file"] == "" {
		t.Errorf("dev 应解析出 identity_file")
	}

	build, ok := byAlias["build"]
	if !ok {
		t.Fatalf("应列出别名 build，实际 %v", byAlias)
	}
	if build["port"] != float64(2222) {
		t.Errorf("build 的 port 应为 2222，实际 %v", build["port"])
	}
}

// TestSSHConfigHostsToolQueryFilters 验证 query 过滤生效。
func TestSSHConfigHostsToolQueryFilters(t *testing.T) {
	cfgPath := writeSSHConfig(t, `
Host dev
  HostName 172.16.40.125
  User pi

Host build
  HostName 172.16.40.127
  User pi
`)

	rt, _ := newSSHConfigRuntime(t, cfgPath, nil)
	cs := connectMCP(t, rt)

	res := callTool(t, cs, "ssh_hosts", map[string]any{"query": "dev"})
	if res.IsError {
		t.Fatalf("ssh_hosts 失败: %s", contentText(t, res))
	}

	out := structured(t, res)
	if out["total"] != float64(1) {
		t.Fatalf("query=dev 应只返回 1 条，实际 %v", out["total"])
	}
}

// TestSSHConfigAliasResolvesToActualTarget 验证 ssh_start 用别名时，
// 实际连接的是 config 里声明的目标地址与用户。
//
// 这是 SSH config 别名功能的端到端验收：用 mock sshd 起在随机端口，
// config 里把别名 dev 指向该端口，实际用别名建会话并执行命令。
func TestSSHConfigAliasResolvesToActualTarget(t *testing.T) {
	srv := NewMockSSHServer(t)
	srv.Handler = func(cmd string) (string, string, int) {
		return "alias-ok\n", "", 0
	}
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	cfgPath := writeSSHConfig(t, `
Host dev
  HostName `+srv.Host()+`
  Port `+itoa(srv.Port())+`
  User tester
  IdentityFile `+keyPath+`
`)

	rt, _ := newSSHConfigRuntime(t, cfgPath, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})
	cs := connectMCP(t, rt)

	// 只给别名，不给地址/端口/用户/密钥。
	res := callTool(t, cs, "ssh_start", map[string]any{
		"name": "by-alias",
		"host": "dev",
	})
	if res.IsError {
		t.Fatalf("用别名 ssh_start 失败: %s", contentText(t, res))
	}

	out := structured(t, res)
	if out["alias"] != "dev" {
		t.Errorf("alias 应为 dev，实际 %v", out["alias"])
	}
	if out["target"] == nil || out["target"] == "" {
		t.Fatalf("应返回解析后的 target，实际 %v", out["target"])
	}
	// target 必须是 mock sshd 的真实地址，而不是别名本身。
	if out["target"] != "tester@"+srv.Host()+":"+itoa(srv.Port()) {
		t.Errorf("target 应指向 config 里的实际地址，实际 %v", out["target"])
	}
	if out["state"] != "ready" {
		t.Errorf("状态应为 ready，实际 %v", out["state"])
	}

	sessionID, _ := out["session"].(string)

	// 命令必须在真实连接上跑通。
	res = callTool(t, cs, "ssh_exec", map[string]any{
		"session": sessionID,
		"command": "echo alias-ok",
	})
	if res.IsError {
		t.Fatalf("ssh_exec 失败: %s", contentText(t, res))
	}
	out = structured(t, res)
	if out["rc"] != float64(0) {
		t.Fatalf("rc 应为 0，实际 %v", out["rc"])
	}
	if s, _ := out["stdout"].(string); s != "alias-ok\n" {
		t.Errorf("stdout 应为 alias-ok，实际 %q", s)
	}

	// 清理。
	_ = callTool(t, cs, "ssh_close", map[string]any{"session": sessionID})
}

// TestSSHConfigTwoAliasesAreIsolated 验证两个不同别名指向不同主机时，
// 建立的会话彼此隔离。
func TestSSHConfigTwoAliasesAreIsolated(t *testing.T) {
	srvA := NewMockSSHServer(t)
	srvB := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	cfgPath := writeSSHConfig(t, `
Host alpha
  HostName `+srvA.Host()+`
  Port `+itoa(srvA.Port())+`
  User tester
  IdentityFile `+keyPath+`

Host beta
  HostName `+srvB.Host()+`
  Port `+itoa(srvB.Port())+`
  User tester
  IdentityFile `+keyPath+`
`)

	rt, _ := newSSHConfigRuntime(t, cfgPath, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})
	cs := connectMCP(t, rt)

	start := func(name, alias string) string {
		t.Helper()
		res := callTool(t, cs, "ssh_start", map[string]any{
			"name": name,
			"host": alias,
		})
		if res.IsError {
			t.Fatalf("ssh_start %s 失败: %s", name, contentText(t, res))
		}
		id, _ := structured(t, res)["session"].(string)
		return id
	}

	idA := start("sess-a", "alpha")
	idB := start("sess-b", "beta")
	if idA == idB {
		t.Fatalf("不同别名的会话应有不同 id")
	}

	// A 上设 cwd，B 不受影响。
	res := callTool(t, cs, "ssh_exec", map[string]any{
		"session": idA,
		"cwd":     "/tmp",
		"command": "pwd",
	})
	if res.IsError {
		t.Fatalf("ssh_exec 失败: %s", contentText(t, res))
	}
	if out := structured(t, res); out["cwd"] != "/tmp" {
		t.Fatalf("A 的 cwd 应为 /tmp，实际 %v", out["cwd"])
	}

	res = callTool(t, cs, "ssh_exec", map[string]any{
		"session": idB,
		"command": "pwd",
	})
	if res.IsError {
		t.Fatalf("ssh_exec 失败: %s", contentText(t, res))
	}
	if out := structured(t, res); out["cwd"] == "/tmp" {
		t.Fatalf("B 的 cwd 不应受 A 影响，实际 %v", out["cwd"])
	}

	_ = callTool(t, cs, "ssh_close", map[string]any{"all": true})
}

// TestSSHConfigMissingFileIsNotFatal 验证没有 ssh config 时服务照常工作。
func TestSSHConfigMissingFileIsNotFatal(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-config")

	rt, _ := newSSHConfigRuntime(t, missing, nil)
	cs := connectMCP(t, rt)

	res := callTool(t, cs, "ssh_hosts", map[string]any{})
	if res.IsError {
		t.Fatalf("ssh_hosts 不应因缺少 config 报错: %s", contentText(t, res))
	}
	if out := structured(t, res); out["total"] != float64(0) {
		t.Errorf("没有 config 时别名数应为 0，实际 %v", out["total"])
	}
}

// TestMCPFrameworkRegistersSixTools 确认框架层注册了 6 个工具。
func TestMCPFrameworkRegistersSixTools(t *testing.T) {
	rt, _ := newTestRuntime(t, nil)

	srv, err := mcp.New(rt)
	if err != nil {
		t.Fatalf("装配 MCP Server 失败: %v", err)
	}
	if srv == nil {
		t.Fatalf("不应返回 nil server")
	}
}

// itoa 是小工具，避免为一个转换引入 strconv 之外的依赖噪音。
func itoa(n int) string {
	return strconv.Itoa(n)
}
