package tools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/meanshe/ssh-mcp/internal/sshconfig"
)

// writeSSHConfig 写一个临时 ssh config 并返回解析后的 Config。
func writeSSHConfig(t *testing.T, content string) *sshconfig.Config {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写临时 config 失败: %v", err)
	}
	cfg, err := sshconfig.Load(path)
	if err != nil {
		t.Fatalf("解析临时 config 失败: %v", err)
	}
	return cfg
}

// 别名解析后应得到实际地址、用户与端口。
func TestResolveAlias(t *testing.T) {
	cfg := writeSSHConfig(t, `
Host dev
    HostName 172.16.40.125
    User pi
    Port 22
    IdentityFile ~/.ssh/workbuddy_ops_ed25519
`)
	res, err := resolveHost(cfg, "dev", "", 0, "")
	if err != nil {
		t.Fatalf("resolveHost 失败: %v", err)
	}
	if res.Alias != "dev" {
		t.Errorf("Alias 应为 dev，实际 %q", res.Alias)
	}
	if res.Host != "172.16.40.125" {
		t.Errorf("Host 应为 172.16.40.125，实际 %q", res.Host)
	}
	if res.User != "pi" {
		t.Errorf("User 应为 pi，实际 %q", res.User)
	}
	if res.Port != 22 {
		t.Errorf("Port 应为 22，实际 %d", res.Port)
	}
	if res.IdentityFile == "" {
		t.Error("应继承 IdentityFile")
	}
	if !res.FromConfig {
		t.Error("FromConfig 应为 true")
	}
}

// 调用方显式参数优先于 ssh_config。
func TestResolveExplicitParamsWin(t *testing.T) {
	cfg := writeSSHConfig(t, `
Host dev
    HostName 172.16.40.125
    User pi
    Port 22
`)
	res, err := resolveHost(cfg, "dev", "root", 2222, "/tmp/custom_key")
	if err != nil {
		t.Fatalf("resolveHost 失败: %v", err)
	}
	if res.User != "root" {
		t.Errorf("User 应为显式传入的 root，实际 %q", res.User)
	}
	if res.Port != 2222 {
		t.Errorf("Port 应为显式传入的 2222，实际 %d", res.Port)
	}
	if res.IdentityFile != "/tmp/custom_key" {
		t.Errorf("IdentityFile 应为显式传入的值，实际 %q", res.IdentityFile)
	}
	// HostName 仍来自 config —— 调用方没有覆盖它的手段。
	if res.Host != "172.16.40.125" {
		t.Errorf("Host 应为 172.16.40.125，实际 %q", res.Host)
	}
}

// config 优先于全局默认值。
func TestResolveConfigBeatsGlobalDefaults(t *testing.T) {
	cfg := writeSSHConfig(t, `
Host dev
    HostName 172.16.40.125
    User pi
    Port 22
`)
	res, err := resolveHost(cfg, "dev", "", 0, "")
	if err != nil {
		t.Fatalf("resolveHost 失败: %v", err)
	}
	res.applyDefaults("globaluser", 2200, "/tmp/global_key")
	if res.User != "pi" {
		t.Errorf("User 应取 config 的 pi，实际 %q", res.User)
	}
	if res.Port != 22 {
		t.Errorf("Port 应取 config 的 22，实际 %d", res.Port)
	}
	if res.IdentityFile != "/tmp/global_key" {
		t.Errorf("IdentityFile 应回落到全局默认，实际 %q", res.IdentityFile)
	}
}

// 未配置的名称按字面主机名处理。
func TestResolveUnknownHostIsLiteral(t *testing.T) {
	cfg := writeSSHConfig(t, `
Host dev
    HostName 172.16.40.125
`)
	res, err := resolveHost(cfg, "10.0.0.7", "", 0, "")
	if err != nil {
		t.Fatalf("resolveHost 失败: %v", err)
	}
	if res.Alias != "" {
		t.Errorf("未配置的名称不应有别名，实际 %q", res.Alias)
	}
	if res.Host != "10.0.0.7" {
		t.Errorf("Host 应保持字面值 10.0.0.7，实际 %q", res.Host)
	}
	if res.FromConfig {
		t.Error("未命中 config 时 FromConfig 应为 false")
	}
}

// IP 字面量不应被 Host * 块里的 HostName 改道。
func TestResolveIPNotRedirectedByWildcard(t *testing.T) {
	cfg := writeSSHConfig(t, `
Host *
    HostName 10.255.255.1
    User ops
`)
	res, err := resolveHost(cfg, "172.16.40.125", "", 0, "")
	if err != nil {
		t.Fatalf("resolveHost 失败: %v", err)
	}
	if res.Host != "172.16.40.125" {
		t.Errorf("IP 不应被改道，实际 %q", res.Host)
	}
	// User 仍然继承 —— 与 OpenSSH 一致。
	if res.User != "ops" {
		t.Errorf("User 应继承 ops，实际 %q", res.User)
	}
	if res.Alias != "" {
		t.Errorf("IP 不应被识别为别名，实际 %q", res.Alias)
	}
}

// HostKeyAlias 应从 config 透传。
func TestResolveHostKeyAlias(t *testing.T) {
	cfg := writeSSHConfig(t, `
Host dev
    HostName 172.16.40.125
    HostKeyAlias dev-key
`)
	res, err := resolveHost(cfg, "dev", "", 0, "")
	if err != nil {
		t.Fatalf("resolveHost 失败: %v", err)
	}
	if res.HostKeyAlias != "dev-key" {
		t.Errorf("HostKeyAlias 应为 dev-key，实际 %q", res.HostKeyAlias)
	}
}

// 全局块（在首个 Host 之前）的参数应被继承。
func TestResolveGlobalParams(t *testing.T) {
	cfg := writeSSHConfig(t, `
User globaluser
Port 2022

Host dev
    HostName 172.16.40.125
`)
	res, err := resolveHost(cfg, "dev", "", 0, "")
	if err != nil {
		t.Fatalf("resolveHost 失败: %v", err)
	}
	if res.User != "globaluser" {
		t.Errorf("User 应继承全局值 globaluser，实际 %q", res.User)
	}
	if res.Port != 2022 {
		t.Errorf("Port 应继承全局值 2022，实际 %d", res.Port)
	}
	// HostName 来自显式块。
	if res.Host != "172.16.40.125" {
		t.Errorf("Host 应为 172.16.40.125，实际 %q", res.Host)
	}
}

// nil 配置不应 panic，按字面处理。
func TestResolveNilConfig(t *testing.T) {
	res, err := resolveHost(nil, "10.0.0.7", "root", 22, "")
	if err != nil {
		t.Fatalf("resolveHost 失败: %v", err)
	}
	if res.Host != "10.0.0.7" || res.User != "root" || res.Port != 22 {
		t.Errorf("nil 配置下应保留原值，实际 %+v", res)
	}
}

// describeAlias 的输出应包含别名与实际目标。
func TestDescribeAlias(t *testing.T) {
	r := &resolvedHost{Alias: "dev", Host: "172.16.40.125", User: "pi", Port: 22}
	got := describeAlias(r)
	want := `主机别名 "dev" → pi@172.16.40.125:22`
	if got != want {
		t.Errorf("describeAlias 应为 %q，实际 %q", want, got)
	}
	// 无别名时返回空串。
	if s := describeAlias(&resolvedHost{Host: "1.2.3.4"}); s != "" {
		t.Errorf("无别名时应返回空串，实际 %q", s)
	}
}

// applyDefaults 只填空缺，不覆盖已有值。
func TestApplyDefaults(t *testing.T) {
	r := &resolvedHost{Host: "1.2.3.4", User: "pi", Port: 22, IdentityFile: "/k"}
	r.applyDefaults("globaluser", 2200, "/global_key")
	if r.User != "pi" || r.Port != 22 || r.IdentityFile != "/k" {
		t.Errorf("已有值不应被默认值覆盖，实际 %+v", r)
	}
}

// 空 host 在 applyDefaults 后回落到 localhost。
func TestApplyDefaultsFallbacks(t *testing.T) {
	r := &resolvedHost{}
	r.applyDefaults("globaluser", 2200, "/global_key")
	if r.Host != "localhost" {
		t.Errorf("Host 应回落到 localhost，实际 %q", r.Host)
	}
	if r.User != "globaluser" {
		t.Errorf("User 应回落到 globaluser，实际 %q", r.User)
	}
	if r.Port != 2200 {
		t.Errorf("Port 应回落到 2200，实际 %d", r.Port)
	}
	if r.IdentityFile != "/global_key" {
		t.Errorf("IdentityFile 应回落到 /global_key，实际 %q", r.IdentityFile)
	}
}

// checkPort 拒绝越界端口。
func TestCheckPort(t *testing.T) {
	if err := (&resolvedHost{Port: 0}).checkPort(); err == nil {
		t.Error("端口 0 应被拒绝")
	}
	if err := (&resolvedHost{Port: 70000}).checkPort(); err == nil {
		t.Error("端口 70000 应被拒绝")
	}
	if err := (&resolvedHost{Port: 22}).checkPort(); err != nil {
		t.Errorf("端口 22 应通过，实际 %v", err)
	}
}

// isIPLike 的判定。
func TestIsIPLike(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"172.16.40.125", true},
		{"10.0.0.1", true},
		{"fe80::1", true},
		{"dev", false},
		{"example.com", false},
		{"1.2.3.4.5", false},
		{"", false},
	}
	for _, c := range cases {
		if got := isIPLike(c.in); got != c.want {
			t.Errorf("isIPLike(%q) = %v，期望 %v", c.in, got, c.want)
		}
	}
}
