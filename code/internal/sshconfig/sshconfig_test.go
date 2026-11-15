package sshconfig

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeConfig 写一个临时 ssh config 文件并返回其路径。
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写临时 config 失败: %v", err)
	}
	return path
}

// ---------------------------------------------------------------------------
// 基础解析
// ---------------------------------------------------------------------------

// 最基本的 Host 别名 → HostName 映射。
func TestLookupBasicAlias(t *testing.T) {
	path := writeConfig(t, `
Host dev
    HostName 172.16.40.125
    User root
    Port 22
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.HostName != "172.16.40.125" {
		t.Errorf("HostName 应为 172.16.40.125，实际 %q", e.HostName)
	}
	if e.User != "root" {
		t.Errorf("User 应为 root，实际 %q", e.User)
	}
	if e.Port != 22 {
		t.Errorf("Port 应为 22，实际 %d", e.Port)
	}
	if e.Target() != "172.16.40.125" {
		t.Errorf("Target 应为 172.16.40.125，实际 %q", e.Target())
	}
	if !e.Literal {
		t.Error("字面量 Host 块命中的别名 Literal 应为 true")
	}
}

// 未配置的别名不应命中。
//
// 注意：Host * 通配块会匹配任意名称，但那只提供默认参数，
// 不代表该名称是配置里真实存在的别名。
func TestLookupMissingAlias(t *testing.T) {
	path := writeConfig(t, `
Host dev
    HostName 172.16.40.125
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("nosuch")
	if ok {
		t.Error("未配置的别名不应命中")
	}
	if e == nil {
		t.Fatal("未命中时也应返回非 nil 的 Entry")
	}
	if e.HostName != "" {
		t.Errorf("未命中时不应有 HostName，实际 %q", e.HostName)
	}
}

// 别名匹配大小写不敏感。
func TestLookupIsCaseInsensitive(t *testing.T) {
	path := writeConfig(t, `
Host Dev
    HostName 172.16.40.125
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("小写别名应命中 Dev")
	}
	if e.HostName != "172.16.40.125" {
		t.Errorf("HostName 应为 172.16.40.125，实际 %q", e.HostName)
	}
	if !e.Literal {
		t.Error("大小写不同的字面量命中仍应是 Literal")
	}
}

// IdentityFile 与 HostKeyAlias 解析。
func TestLookupIdentityFileAndHostKeyAlias(t *testing.T) {
	path := writeConfig(t, `
Host prod
    HostName 10.0.0.9
    IdentityFile /home/u/.ssh/id_prod
    HostKeyAlias prod-key
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("prod")
	if !ok {
		t.Fatal("应命中别名 prod")
	}
	if e.IdentityFile != "/home/u/.ssh/id_prod" {
		t.Errorf("IdentityFile 解析错误，实际 %q", e.IdentityFile)
	}
	if e.HostKeyAlias != "prod-key" {
		t.Errorf("HostKeyAlias 解析错误，实际 %q", e.HostKeyAlias)
	}
}

// ---------------------------------------------------------------------------
// 通配符与排除
// ---------------------------------------------------------------------------

// Host * 通配块应覆盖所有名称并提供默认参数，
// 但不构成「配置里真实存在的别名」。
func TestWildcardHostMatchesButNotLiteral(t *testing.T) {
	path := writeConfig(t, `
Host *
    User ops
    Port 2222
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("172.16.40.125")
	if ok {
		t.Error("仅通配块命中时不应算真实别名")
	}
	if e == nil {
		t.Fatal("未命中真实别名时也应返回 Entry")
	}
	if e.User != "ops" {
		t.Errorf("User 应继承 ops，实际 %q", e.User)
	}
	if e.Port != 2222 {
		t.Errorf("Port 应继承 2222，实际 %d", e.Port)
	}
	if e.Literal {
		t.Error("仅通配块命中时 Literal 应为 false")
	}
}

// Host * 通配块里的 HostName 不得被字面量名称采纳 ——
// 否则 IP 直连会被改道到别的主机。
func TestWildcardHostNameIsNotAdopted(t *testing.T) {
	path := writeConfig(t, `
Host *
    HostName 10.255.255.1
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("172.16.40.125")
	if ok {
		t.Error("IP 不是配置里声明的别名，不应算命中")
	}
	if e == nil {
		t.Fatal("应返回非 nil 的 Entry")
	}
	if !e.Matched {
		t.Error("Host * 应匹配任意名称，Matched 应为 true")
	}
	if e.HostNameLiteral {
		t.Error("通配块的 HostName 不应被标记为字面量")
	}
}

// * 与 ? 通配符。
func TestGlobPatterns(t *testing.T) {
	path := writeConfig(t, `
Host *.example.com
    User devuser
    Port 2200

Host db?
    User dbuser
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}

	e, ok := cfg.Lookup("app.example.com")
	if !ok {
		t.Fatal("*.example.com 应匹配 app.example.com")
	}
	if e.User != "devuser" {
		t.Errorf("User 应为 devuser，实际 %q", e.User)
	}
	e2, ok := cfg.Lookup("db1")
	if !ok {
		t.Fatal("db? 应匹配 db1")
	}
	if e2.User != "dbuser" {
		t.Errorf("User 应为 dbuser，实际 %q", e2.User)
	}

	// db? 不匹配 db12 —— 通配块未命中，名字不是真实别名。
	if _, ok := cfg.Lookup("db12"); ok {
		t.Error("db? 不应匹配 db12")
	}
}

// '!' 排除：被排除的名称不应命中该块。
//
// 对齐 OpenSSH：块内任一否定模式命中即否决整块。
func TestNegatedPatternExcludes(t *testing.T) {
	path := writeConfig(t, `
Host *.example.com !secret.example.com
    User devuser
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}

	e, ok := cfg.Lookup("app.example.com")
	if !ok {
		t.Error("app.example.com 应命中")
	}
	if e == nil || e.User != "devuser" {
		t.Errorf("User 应为 devuser，实际 %+v", e)
	}

	// secret.example.com 被否定模式否决 —— 整块不生效。
	se, ok := cfg.Lookup("secret.example.com")
	if ok {
		t.Error("secret.example.com 被 ! 排除，不应算真实别名")
	}
	if se != nil && se.User == "devuser" {
		t.Error("被否定的块不应贡献任何参数")
	}
}

// '!' 排除在块内生效，但不影响其他块的命中。
func TestNegatedPatternDoesNotKillOtherBlocks(t *testing.T) {
	path := writeConfig(t, `
Host secret
    User root

Host !secret
    Port 2200
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("secret")
	if !ok {
		t.Fatal("secret 应命中 Host secret 块")
	}
	if e.User != "root" {
		t.Errorf("User 应为 root，实际 %q", e.User)
	}
}

// ---------------------------------------------------------------------------
// first-wins 语义
// ---------------------------------------------------------------------------

// 同一参数取第一次取到的值。
func TestFirstWins(t *testing.T) {
	path := writeConfig(t, `
Host dev
    User first
    Port 2201

Host dev
    User second
    Port 2202
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.User != "first" {
		t.Errorf("User 应取首次值 first，实际 %q", e.User)
	}
	if e.Port != 2201 {
		t.Errorf("Port 应取首次值 2201，实际 %d", e.Port)
	}
}

// 首个 Host 之前的全局参数等价于 Host *，并按 first-wins 优先。
func TestGlobalParamsBeforeFirstHost(t *testing.T) {
	path := writeConfig(t, `
User globaluser
Port 2022

Host dev
    HostName 172.16.40.125
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.User != "globaluser" {
		t.Errorf("User 应继承全局值 globaluser，实际 %q", e.User)
	}
	if e.Port != 2022 {
		t.Errorf("Port 应继承全局值 2022，实际 %d", e.Port)
	}
	if e.HostName != "172.16.40.125" {
		t.Errorf("HostName 应为 172.16.40.125，实际 %q", e.HostName)
	}
}

// 全局块必须排在所有 Host 块之前参与 first-wins。
func TestGlobalParamsTakePrecedenceOverHostBlock(t *testing.T) {
	path := writeConfig(t, `
User globaluser

Host dev
    User hostuser
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.User != "globaluser" {
		t.Errorf("全局参数位置更靠前，应胜出，实际 %q", e.User)
	}
}

// 显式 Host 块优先于更靠后的 Host * 块。
func TestExplicitBlockBeatsLaterWildcard(t *testing.T) {
	path := writeConfig(t, `
Host dev
    User devuser

Host *
    User wilduser
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.User != "devuser" {
		t.Errorf("User 应为 devuser，实际 %q", e.User)
	}
}

// ---------------------------------------------------------------------------
// 语法容错
// ---------------------------------------------------------------------------

// 三种写法都要支持：Keyword value / Keyword=value / Keyword = value。
func TestParseStyles(t *testing.T) {
	path := writeConfig(t, "Host dev\n    HostName=172.16.40.125\n    User = root\n    Port 22\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.HostName != "172.16.40.125" {
		t.Errorf("HostName 应为 172.16.40.125，实际 %q", e.HostName)
	}
	if e.User != "root" {
		t.Errorf("User 应为 root，实际 %q", e.User)
	}
}

// 整行 # 开头是注释；值后面「空格 + #」也是注释。
func TestComments(t *testing.T) {
	path := writeConfig(t, `
# 整行注释
Host dev
    HostName 172.16.40.125
    User root # 行尾注释
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.User != "root" {
		t.Errorf("User 应为 root，实际 %q", e.User)
	}
}

// 值中间的 #（前面无空格）属于值本身 —— 对齐 OpenSSH。
func TestHashInsideValueIsKept(t *testing.T) {
	path := writeConfig(t, `
Host dev
    User ro#ot
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.User != "ro#ot" {
		t.Errorf("User 应为 ro#ot，实际 %q", e.User)
	}
}

// 双引号内的 # 是值的一部分 —— 对齐 OpenSSH。
func TestHashInsideQuotesIsKept(t *testing.T) {
	path := writeConfig(t, `
Host dev
    User "ro #ot"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.User != "ro #ot" {
		t.Errorf("User 应为 'ro #ot'，实际 %q", e.User)
	}
}

// 双引号内的空格保留。
func TestQuotedValueKeepsSpaces(t *testing.T) {
	path := writeConfig(t, `
Host dev
    HostName "172.16.40.125"
    User "root user"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.User != "root user" {
		t.Errorf("User 应为 'root user'，实际 %q", e.User)
	}
}

// Match 块不解析，其后的参数忽略到下一个 Host。
func TestMatchBlockIsIgnored(t *testing.T) {
	path := writeConfig(t, `
Host dev
    HostName 172.16.40.125

Match host other
    User matched
    Port 2999

Host prod
    HostName 10.0.0.9
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.User == "matched" {
		t.Error("Match 块里的参数不应被解析")
	}
	if e.Port == 2999 {
		t.Error("Match 块里的 Port 不应被解析")
	}

	p, ok := cfg.Lookup("prod")
	if !ok {
		t.Fatal("应命中别名 prod")
	}
	if p.User == "matched" {
		t.Error("Match 块参数不应泄漏到后续 Host 块")
	}
}

// 非法端口应被忽略，回落到默认值而不是解析失败。
func TestInvalidPortFallsBack(t *testing.T) {
	path := writeConfig(t, `
Host dev
    HostName 172.16.40.125
    Port notaport
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.Port != 0 {
		t.Errorf("非法端口应被忽略，实际 %d", e.Port)
	}
}

// ---------------------------------------------------------------------------
// Token 展开
// ---------------------------------------------------------------------------

// %h / %r / %p 占位符。
func TestTokenExpansion(t *testing.T) {
	path := writeConfig(t, `
Host dev
    HostName %h.local
    User deploy
    Port 2222
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.HostName != "dev.local" {
		t.Errorf("%%h 应展开为别名，实际 %q", e.HostName)
	}
}

// %% 应展开为字面量 %。
func TestPercentEscape(t *testing.T) {
	path := writeConfig(t, `
Host dev
    HostName 10.%%.0.1
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	if e.HostName != "10.%.0.1" {
		t.Errorf("HostName 应为 10.%%.0.1，实际 %q", e.HostName)
	}
}

// IdentityFile 里的 ~ 展开为主目录。
func TestTildeExpansion(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("取不到用户主目录，跳过")
	}
	path := writeConfig(t, `
Host dev
    HostName 172.16.40.125
    IdentityFile ~/.ssh/id_ed25519
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("应命中别名 dev")
	}
	want := filepath.Join(home, ".ssh", "id_ed25519")
	if e.IdentityFile != want {
		t.Errorf("IdentityFile 应展开为 %q，实际 %q", want, e.IdentityFile)
	}
}

// ---------------------------------------------------------------------------
// Include
// ---------------------------------------------------------------------------

// Include 应把被包含文件的块内联进来。
func TestIncludeExpandsBlocks(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "hosts.d")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "dev"), []byte(
		"Host dev\n    HostName 172.16.40.125\n    User root\n"), 0o600); err != nil {
		t.Fatalf("写子文件失败: %v", err)
	}
	main := filepath.Join(dir, "config")
	if err := os.WriteFile(main, []byte("Include hosts.d/*\n"), 0o600); err != nil {
		t.Fatalf("写主文件失败: %v", err)
	}

	cfg, err := Load(main)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	e, ok := cfg.Lookup("dev")
	if !ok {
		t.Fatal("Include 进来的别名应可见")
	}
	if e.HostName != "172.16.40.125" {
		t.Errorf("HostName 应为 172.16.40.125，实际 %q", e.HostName)
	}
}

// 自包含 Include 不能导致死循环。
func TestIncludeSelfReferenceTerminates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte("Include config\nHost dev\n    HostName 1.1.1.1\n"), 0o600); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		cfg, err := Load(path)
		if err != nil {
			t.Errorf("Load 应成功返回，实际错误: %v", err)
			return
		}
		if _, ok := cfg.Lookup("dev"); !ok {
			t.Error("自包含场景下别名仍应可解析")
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("自包含 Include 未能终止")
	}
}

// ---------------------------------------------------------------------------
// 边界
// ---------------------------------------------------------------------------

// 文件不存在不是故障，返回空配置。
func TestLoadMissingFileIsNotError(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "nope"))
	if err != nil {
		t.Fatalf("文件不存在不应报错: %v", err)
	}
	if cfg == nil {
		t.Fatal("应返回非 nil 的空配置")
	}
	if len(cfg.List()) != 0 {
		t.Error("空配置不应列出任何别名")
	}
}

// 空路径不应报错。
func TestLoadEmptyPath(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("空路径不应报错: %v", err)
	}
	if cfg == nil {
		t.Fatal("应返回非 nil 的空配置")
	}
}

// List 按别名排序，且不列通配符。
func TestListIsSortedAndSkipsWildcards(t *testing.T) {
	path := writeConfig(t, `
Host zeta
    HostName 10.0.0.3

Host alpha
    HostName 10.0.0.1

Host *
    User globaluser

Host *.example.com
    User devuser
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	list := cfg.List()
	if len(list) != 2 {
		t.Fatalf("应只列出 2 个具体别名，实际 %d 个: %+v", len(list), list)
	}
	if list[0].Alias != "alpha" {
		t.Errorf("第 1 个应为 alpha，实际 %q", list[0].Alias)
	}
	if list[1].Alias != "zeta" {
		t.Errorf("第 2 个应为 zeta，实际 %q", list[1].Alias)
	}
}

// List 出来的条目要带出来源文件与行号。
func TestListCarriesSource(t *testing.T) {
	path := writeConfig(t, "Host dev\n    HostName 172.16.40.125\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	list := cfg.List()
	if len(list) != 1 {
		t.Fatalf("应列出 1 个别名，实际 %d", len(list))
	}
	if list[0].Source != path {
		t.Errorf("Source 应为 %q，实际 %q", path, list[0].Source)
	}
	if list[0].Line != 1 {
		t.Errorf("Line 应为 1，实际 %d", list[0].Line)
	}
}

// List 去重：同一别名在多个块出现只列一次。
func TestListDeduplicates(t *testing.T) {
	path := writeConfig(t, `
Host dev
    HostName 10.0.0.1

Host dev
    HostName 10.0.0.2
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if got := len(cfg.List()); got != 1 {
		t.Errorf("同名别名应只列 1 次，实际 %d", got)
	}
}

// Path 返回配置路径。
func TestPathAccessor(t *testing.T) {
	path := writeConfig(t, "Host dev\n    HostName 1.1.1.1\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Path() != path {
		t.Errorf("Path 应为 %q，实际 %q", path, cfg.Path())
	}
}

// nil 配置的 Lookup / List 必须安全。
func TestNilConfigIsSafe(t *testing.T) {
	var cfg *Config
	if _, ok := cfg.Lookup("dev"); ok {
		t.Error("nil 配置不应命中")
	}
	if got := cfg.List(); len(got) != 0 {
		t.Errorf("nil 配置应返回空列表，实际 %d", len(got))
	}
}

// Host 块可一次写多个别名。
func TestMultiplePatternsInOneHostBlock(t *testing.T) {
	path := writeConfig(t, `
Host dev test staging
    HostName 172.16.40.125
    User root
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	for _, alias := range []string{"dev", "test", "staging"} {
		e, ok := cfg.Lookup(alias)
		if !ok {
			t.Errorf("别名 %s 应命中", alias)
			continue
		}
		if e.HostName != "172.16.40.125" {
			t.Errorf("别名 %s 的 HostName 应为 172.16.40.125，实际 %q", alias, e.HostName)
		}
	}
}

// globMatch 的大小写不敏感与通配语义。
func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"*", "anything", true},
		{"*.example.com", "app.example.com", true},
		{"*.example.com", "app.example.org", false},
		{"db?", "db1", true},
		{"db?", "db12", false},
		{"DEV", "dev", true},
		{"dev", "DEV", true},
		{"*", "", true},
	}
	for _, c := range cases {
		if got := globMatch(c.pattern, c.name); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v，期望 %v", c.pattern, c.name, got, c.want)
		}
	}
}

// parseConfigLine 的返回值契约。
func TestParseConfigLine(t *testing.T) {
	kw, args, ok := parseConfigLine("  Host   dev prod  ")
	if !ok || kw != "Host" || len(args) != 2 {
		t.Errorf("解析失败: kw=%q args=%v ok=%v", kw, args, ok)
	}
	if _, _, ok := parseConfigLine("# 注释"); ok {
		t.Error("注释行不应被解析")
	}
	if _, _, ok := parseConfigLine("   "); ok {
		t.Error("空行不应被解析")
	}
	if _, _, ok := parseConfigLine("Host"); ok {
		t.Error("无参数行不应被解析")
	}
	// 空格后的 # 开始注释，其后内容丢弃。
	kw2, args2, ok2 := parseConfigLine("User root # tail")
	if !ok2 || kw2 != "User" || args2[0] != "root" {
		t.Errorf("行尾注释解析错误: kw=%q args=%v ok=%v", kw2, args2, ok2)
	}
	// 值中间的 # 没有前置空格，属于值的一部分。
	kw3, args3, ok3 := parseConfigLine("User ro#ot")
	if !ok3 || kw3 != "User" || args3[0] != "ro#ot" {
		t.Errorf("值内 # 解析错误: kw=%q args=%v ok=%v", kw3, args3, ok3)
	}
}
