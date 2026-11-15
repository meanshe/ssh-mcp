package install

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
)

// newTestConfig 构造一个隔离的安装配置。
func newTestConfig(t *testing.T) *config.Config {
	t.Helper()

	dir := t.TempDir()
	return &config.Config{
		DefaultUser:       "tester",
		DefaultPort:       22,
		IdentityFile:      filepath.Join(dir, "id_ed25519"),
		KnownHostsFile:    filepath.Join(dir, "known_hosts"),
		DefaultKeyType:    "ed25519",
		ConnectTimeout:    5 * 1e9,
		StrictHostKey:     "accept-new",
		MaxOutputBytes:    1 << 20,
		HistorySize:       20,
		MaxSessions:       8,
		SessionTTL:        1800 * 1e9,
		MaxLifetime:       14400 * 1e9,
		ReaperInterval:    15 * 1e9,
		ExecTimeout:       60 * 1e9,
		KeepaliveInterval: 15 * 1e9,
		KeepaliveCountMax: 3,
		ReconnectAttempts: 1,
		CloseGrace:        2000 * 1e6,
	}
}

// ---------------------------------------------------------------------------
// U11：密钥生成、幂等、force 备份
// ---------------------------------------------------------------------------

// ed25519 密钥生成后应同时存在私钥与公钥文件。
func TestEnsureKeyPairGeneratesBothFiles(t *testing.T) {
	cfg := newTestConfig(t)
	in := New(cfg)

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_test")

	pub, fp, err := in.ensureKeyPair(keyPath, "ed25519", false)
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}

	if !strings.HasPrefix(pub, "ssh-ed25519 ") {
		t.Errorf("公钥前缀不对: %s", pub)
	}
	if !strings.HasPrefix(fp, "SHA256:") {
		t.Errorf("指纹格式不对: %s", fp)
	}

	if _, err := os.Stat(privateKeyPath(keyPath)); err != nil {
		t.Errorf("私钥文件应存在: %v", err)
	}
	if _, err := os.Stat(publicKeyPath(keyPath)); err != nil {
		t.Errorf("公钥文件应存在: %v", err)
	}
}

// 私钥权限必须是 0600。
//
// Windows 没有 POSIX 权限位，os.Chmod 在其上不生效，
// 因此该断言只在类 Unix 平台执行；开发机为 Windows 时跳过。
func TestPrivateKeyPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 POSIX 权限位，权限断言在目标 Linux 平台有效")
	}

	cfg := newTestConfig(t)
	in := New(cfg)

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_test")
	if _, _, err := in.ensureKeyPair(keyPath, "ed25519", false); err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}

	info, err := os.Stat(privateKeyPath(keyPath))
	if err != nil {
		t.Fatalf("读取私钥属性失败: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("私钥权限应为 0600，实际 %o", perm)
	}
}

// 已存在私钥被重写后，权限仍必须是 0600。
//
// os.WriteFile 对已存在文件不修改权限，若不显式 Chmod，
// 旧密钥文件会残留宽权限。
func TestPrivateKeyPermissionsEnforcedOnRewrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 POSIX 权限位，权限断言在目标 Linux 平台有效")
	}

	cfg := newTestConfig(t)
	in := New(cfg)

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_test")
	if _, _, err := in.ensureKeyPair(keyPath, "ed25519", false); err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}

	// 人为放宽权限，模拟历史遗留。
	if err := os.Chmod(privateKeyPath(keyPath), 0o644); err != nil {
		t.Fatalf("放宽权限失败: %v", err)
	}

	// 重写私钥（force 走备份+新写）。
	if _, _, err := in.ensureKeyPair(keyPath, "ed25519", true); err != nil {
		t.Fatalf("force 重写失败: %v", err)
	}

	info, err := os.Stat(privateKeyPath(keyPath))
	if err != nil {
		t.Fatalf("读取私钥属性失败: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("重写后私钥权限应为 0600，实际 %o", perm)
	}
}

// 已存在的密钥不得被覆盖（幂等）。
func TestEnsureKeyPairIsIdempotent(t *testing.T) {
	cfg := newTestConfig(t)
	in := New(cfg)

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_test")

	pub1, fp1, err := in.ensureKeyPair(keyPath, "ed25519", false)
	if err != nil {
		t.Fatalf("首次生成失败: %v", err)
	}

	before, err := os.ReadFile(privateKeyPath(keyPath))
	if err != nil {
		t.Fatalf("读取私钥失败: %v", err)
	}

	// 再次调用不应改动任何文件。
	pub2, fp2, err := in.ensureKeyPair(keyPath, "ed25519", false)
	if err != nil {
		t.Fatalf("二次调用失败: %v", err)
	}
	if pub1 != pub2 || fp1 != fp2 {
		t.Errorf("二次调用不应生成新密钥")
	}

	after, err := os.ReadFile(privateKeyPath(keyPath))
	if err != nil {
		t.Fatalf("读取私钥失败: %v", err)
	}
	if string(before) != string(after) {
		t.Errorf("私钥内容不应被改动")
	}
}

// force 覆盖前必须备份旧私钥。
func TestEnsureKeyPairForceBacksUp(t *testing.T) {
	cfg := newTestConfig(t)
	in := New(cfg)

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_test")

	pub1, _, err := in.ensureKeyPair(keyPath, "ed25519", false)
	if err != nil {
		t.Fatalf("首次生成失败: %v", err)
	}

	original, err := os.ReadFile(privateKeyPath(keyPath))
	if err != nil {
		t.Fatalf("读取私钥失败: %v", err)
	}

	pub2, _, err := in.ensureKeyPair(keyPath, "ed25519", true)
	if err != nil {
		t.Fatalf("force 覆盖失败: %v", err)
	}
	if pub1 == pub2 {
		t.Errorf("force 应生成新密钥")
	}

	// 备份文件必须存在且内容等于旧私钥。
	backup, err := os.ReadFile(privateKeyPath(keyPath) + ".bak")
	if err != nil {
		t.Fatalf("备份文件应存在: %v", err)
	}
	if string(backup) != string(original) {
		t.Errorf("备份内容应等于旧私钥")
	}
}

// 私钥存在但公钥缺失时，应从私钥重建公钥。
func TestEnsureKeyPairRebuildsMissingPublicKey(t *testing.T) {
	cfg := newTestConfig(t)
	in := New(cfg)

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_test")

	pub1, fp1, err := in.ensureKeyPair(keyPath, "ed25519", false)
	if err != nil {
		t.Fatalf("首次生成失败: %v", err)
	}

	// 删掉公钥。
	if err := os.Remove(publicKeyPath(keyPath)); err != nil {
		t.Fatalf("删除公钥失败: %v", err)
	}

	pub2, fp2, err := in.ensureKeyPair(keyPath, "ed25519", false)
	if err != nil {
		t.Fatalf("重建公钥失败: %v", err)
	}
	if pub1 != pub2 || fp1 != fp2 {
		t.Errorf("重建的公钥应与原来一致")
	}
	if _, err := os.Stat(publicKeyPath(keyPath)); err != nil {
		t.Errorf("公钥文件应被重建: %v", err)
	}
}

// RSA 密钥生成。
func TestEnsureKeyPairRSA(t *testing.T) {
	cfg := newTestConfig(t)
	in := New(cfg)

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_rsa")

	pub, fp, err := in.ensureKeyPair(keyPath, "rsa", false)
	if err != nil {
		t.Fatalf("生成 RSA 密钥失败: %v", err)
	}
	if !strings.HasPrefix(pub, "ssh-rsa ") {
		t.Errorf("RSA 公钥前缀不对: %s", pub)
	}
	if !strings.HasPrefix(fp, "SHA256:") {
		t.Errorf("指纹格式不对: %s", fp)
	}
}

// 非法 key_type 必须被拒。
func TestEnsureKeyPairRejectsInvalidKeyType(t *testing.T) {
	cfg := newTestConfig(t)
	in := New(cfg)

	dir := t.TempDir()
	_, _, err := in.ensureKeyPair(filepath.Join(dir, "id_x"), "dsa", false)
	if err == nil {
		t.Fatalf("非法 key_type 应被拒绝")
	}
}

// ---------------------------------------------------------------------------
// 密码零落地
// ---------------------------------------------------------------------------

// sanitize 必须把密码从文本中剔除。
func TestSanitizeRemovesPassword(t *testing.T) {
	pw := "SuperSecret123"
	text := "failed to auth with password SuperSecret123 for user root"

	got := sanitize(text, pw)
	if strings.Contains(got, pw) {
		t.Errorf("密码不应出现在输出中: %s", got)
	}
}

// 空密码时 sanitize 不应破坏正常文本。
func TestSanitizeWithEmptyPassword(t *testing.T) {
	text := "normal error message"
	if got := sanitize(text, ""); got != text {
		t.Errorf("空密码不应改变文本，实际 %q", got)
	}
}

// manual_command 只含公钥，绝不含密码。
func TestManualCommandContainsNoPassword(t *testing.T) {
	cfg := newTestConfig(t)
	in := New(cfg)

	cmd := in.manualCommand("root", "192.168.1.10", "ssh-ed25519 AAAAC3Nz test@host")

	if strings.Contains(cmd, "password") {
		t.Errorf("manual_command 不应提及密码: %s", cmd)
	}
	if !strings.Contains(cmd, "ssh-ed25519") {
		t.Errorf("manual_command 应含公钥: %s", cmd)
	}
}

// 没有引导密码时，Run 应返回 manual_required 而非尝试分发。
func TestRunWithoutPasswordReturnsManualRequired(t *testing.T) {
	cfg := newTestConfig(t)
	in := New(cfg)

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_test")

	// 用不可路由地址 + 短 ctx 超时，避免验证阶段长时间阻塞。
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	res, err := in.Run(ctx, Options{
		Host:    "192.0.2.1", // TEST-NET-1，保证不可达
		User:    "root",
		Port:    22,
		KeyPath: keyPath,
		KeyType: "ed25519",
	})
	if err != nil {
		t.Fatalf("Run 应成功返回 manual_required: %v", err)
	}
	if res.Method != "manual_required" {
		t.Errorf("方法应为 manual_required，实际 %s", res.Method)
	}
	if res.ManualCommand == "" {
		t.Errorf("应返回人工执行的 manual_command")
	}
	if res.Installed {
		t.Errorf("未实际分发，不应标记 installed")
	}
	// 密码绝不出现在任何输出字段里。
	blob := res.PublicKey + res.ManualCommand + res.NextAction + strings.Join(res.Hints, " ")
	if strings.Contains(blob, "password") && strings.Contains(blob, "=") {
		t.Errorf("输出中不应含密码赋值")
	}
}

// host 为空必须报 INVALID_ARG。
func TestRunRejectsEmptyHost(t *testing.T) {
	cfg := newTestConfig(t)
	in := New(cfg)

	_, err := in.Run(context.Background(), Options{KeyPath: filepath.Join(t.TempDir(), "id")})
	if err == nil {
		t.Fatalf("空 host 应报参数错误")
	}
	if !strings.Contains(err.Error(), "INVALID_ARG") {
		t.Errorf("错误应含 INVALID_ARG，实际: %v", err)
	}
}
