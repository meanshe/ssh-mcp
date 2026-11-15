package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// U10：配置优先级 —— env > config.env > 默认值
// ---------------------------------------------------------------------------

// 写入一份 config.env 文件。
func writeConfigFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写 config.env 失败: %v", err)
	}
	return path
}

// 配置文件中的值应被采用。
func TestLoadReadsConfigFile(t *testing.T) {
	path := writeConfigFile(t, "SSH_MCP_DEFAULT_USER=from-file\nSSH_MCP_DEFAULT_PORT=2222\n")

	c, err := Load(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if c.DefaultUser != "from-file" {
		t.Errorf("默认用户应为 from-file，实际 %s", c.DefaultUser)
	}
	if c.DefaultPort != 2222 {
		t.Errorf("默认端口应为 2222，实际 %d", c.DefaultPort)
	}
}

// 环境变量应覆盖配置文件。
func TestEnvOverridesConfigFile(t *testing.T) {
	path := writeConfigFile(t, "SSH_MCP_DEFAULT_USER=from-file\nSSH_MCP_DEFAULT_PORT=2222\n")

	t.Setenv("SSH_MCP_DEFAULT_USER", "from-env")
	t.Setenv("SSH_MCP_DEFAULT_PORT", "2200")

	c, err := Load(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if c.DefaultUser != "from-env" {
		t.Errorf("默认用户应为 from-env，实际 %s", c.DefaultUser)
	}
	if c.DefaultPort != 2200 {
		t.Errorf("默认端口应为 2200，实际 %d", c.DefaultPort)
	}
}

// 两者都未提供时应使用内置默认值。
func TestLoadFallsBackToDefaults(t *testing.T) {
	path := writeConfigFile(t, "# 空配置\n")

	c, err := Load(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if c.DefaultPort != defaultPort {
		t.Errorf("默认端口应为 %d，实际 %d", defaultPort, c.DefaultPort)
	}
	if c.MaxSessions != defaultMaxSessions {
		t.Errorf("最大会话数应为 %d，实际 %d", defaultMaxSessions, c.MaxSessions)
	}
	if c.SessionTTL.Seconds() != defaultSessionTTL {
		t.Errorf("空闲 TTL 应为 %d，实际 %s", defaultSessionTTL, c.SessionTTL)
	}
}

// 非法的整数配置必须报错，而不是静默忽略。
func TestLoadRejectsNonNumericValue(t *testing.T) {
	path := writeConfigFile(t, "SSH_MCP_DEFAULT_PORT=not-a-number\n")

	if _, err := Load(path); err == nil {
		t.Fatalf("非法的端口值应报错")
	}
}

// 时长型配置按秒解析。
func TestLoadParsesSeconds(t *testing.T) {
	path := writeConfigFile(t, "SSH_MCP_EXEC_TIMEOUT_S=42\n")

	c, err := Load(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if c.ExecTimeout.Seconds() != 42 {
		t.Errorf("执行超时应为 42s，实际 %s", c.ExecTimeout)
	}
}

// Redact 必须不含任何密码字段。
func TestRedactContainsNoPassword(t *testing.T) {
	path := writeConfigFile(t, "SSH_MCP_DEFAULT_USER=u\n")

	c, err := Load(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	red := c.Redact()
	for k := range red {
		lower := strings.ToLower(k)
		if strings.Contains(lower, "password") || strings.Contains(lower, "passwd") {
			t.Errorf("Redact 不应包含密码相关字段: %s", k)
		}
	}
	if _, ok := red["bootstrap_password"]; ok {
		t.Errorf("Redact 不应包含 bootstrap_password")
	}
}

// 引导密码读入后必须立刻从环境变量中清除。
func TestBootstrapPasswordIsUnsetAfterLoad(t *testing.T) {
	path := writeConfigFile(t, "SSH_MCP_DEFAULT_USER=u\n")

	t.Setenv(bootstrapPasswordEnvID, "secret-value")

	c, err := Load(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if c.BootstrapPassword != "secret-value" {
		t.Errorf("引导密码应被读取，实际 %q", c.BootstrapPassword)
	}
	if v, ok := os.LookupEnv(bootstrapPasswordEnvID); ok {
		t.Errorf("引导密码读入后应从环境变量清除，仍存在: %q", v)
	}
}

// ExpandHome 展开 ~ 前缀。
func TestExpandHome(t *testing.T) {
	if got := ExpandHome(""); got != "" {
		t.Errorf("空路径应原样返回，实际 %q", got)
	}
	if got := ExpandHome("/abs/path"); got != "/abs/path" {
		t.Errorf("绝对路径不应被改动，实际 %q", got)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("无法获取用户主目录: %v", err)
	}
	if got := ExpandHome("~/x"); got != filepath.Join(home, "x") {
		t.Errorf("~ 展开错误，实际 %q", got)
	}
}
