package sshx

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// ---------------------------------------------------------------------------
// known_hosts 策略
// ---------------------------------------------------------------------------

// testAddr 返回一个假的远端地址。
// knownhosts 在 remote 为 nil 时会解引用崩溃，因此必须传入合法地址。
func testAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 22}
}

// 生成临时公钥。
func genKeyPair(t *testing.T) ssh.PublicKey {
	t.Helper()

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("构造公钥失败: %v", err)
	}
	return sshPub
}

// accept-new：未知主机应被接受并写入 known_hosts。
func TestKnownHostsAcceptNewAddsUnknownHost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")

	store, err := NewKnownHostStore(path, StrictAcceptNew)
	if err != nil {
		t.Fatalf("创建 known_hosts 失败: %v", err)
	}

	pub := genKeyPair(t)
	cb := store.Callback("")

	if err := cb("10.0.0.1:22", testAddr(), pub); err != nil {
		t.Fatalf("accept-new 应接受未知主机: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("known_hosts 应被写入: %v", err)
	}
	// knownhosts 会规范化主机名（去掉端口），因此只校验主机部分。
	if !strings.Contains(string(data), "10.0.0.1") {
		t.Errorf("known_hosts 内容应含主机名，实际:\n%s", data)
	}
}

// accept-new：已知主机且密钥一致应通过。
func TestKnownHostsAcceptNewAcceptsKnownHost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")

	store, err := NewKnownHostStore(path, StrictAcceptNew)
	if err != nil {
		t.Fatalf("创建 known_hosts 失败: %v", err)
	}

	pub := genKeyPair(t)
	cb := store.Callback("")

	if err := cb("10.0.0.2:22", testAddr(), pub); err != nil {
		t.Fatalf("首次接受失败: %v", err)
	}
	if err := cb("10.0.0.2:22", testAddr(), pub); err != nil {
		t.Fatalf("再次连接同一主机应通过: %v", err)
	}
}

// accept-new：已知主机但密钥变化必须被拒绝，且不得自动覆盖 known_hosts。
func TestKnownHostsRejectsChangedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")

	store, err := NewKnownHostStore(path, StrictAcceptNew)
	if err != nil {
		t.Fatalf("创建 known_hosts 失败: %v", err)
	}

	pub1 := genKeyPair(t)
	pub2 := genKeyPair(t)
	cb := store.Callback("")

	if err := cb("10.0.0.3:22", testAddr(), pub1); err != nil {
		t.Fatalf("首次接受失败: %v", err)
	}

	before, _ := os.ReadFile(path)

	err = cb("10.0.0.3:22", testAddr(), pub2)
	if err == nil {
		t.Fatalf("密钥变化必须被拒绝")
	}
	if !strings.Contains(err.Error(), "HOST_KEY_REJECTED") {
		t.Errorf("错误码应为 HOST_KEY_REJECTED，实际: %v", err)
	}

	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Errorf("指纹不符时不得覆盖 known_hosts")
	}
}

// strict：未知主机必须被拒绝。
func TestKnownHostsStrictRejectsUnknownHost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")

	store, err := NewKnownHostStore(path, StrictVerify)
	if err != nil {
		t.Fatalf("创建 known_hosts 失败: %v", err)
	}

	pub := genKeyPair(t)
	cb := store.Callback("")

	err = cb("10.0.0.4:22", testAddr(), pub)
	if err == nil {
		t.Fatalf("strict 策略下未知主机必须被拒绝")
	}
	if !strings.Contains(err.Error(), "HOST_KEY_UNSUPPORTED") {
		t.Errorf("错误码应为 HOST_KEY_UNSUPPORTED，实际: %v", err)
	}
}

// off：完全跳过校验。
func TestKnownHostsOffSkipsVerification(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")

	store, err := NewKnownHostStore(path, StrictOff)
	if err != nil {
		t.Fatalf("创建 known_hosts 失败: %v", err)
	}

	pub := genKeyPair(t)
	cb := store.Callback("")

	if err := cb("10.0.0.5:22", testAddr(), pub); err != nil {
		t.Fatalf("off 策略不应报错: %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Errorf("off 策略不应写 known_hosts")
	}
}

// 非法策略回落到 accept-new。
func TestKnownHostsInvalidPolicyFallsBack(t *testing.T) {
	store, err := NewKnownHostStore(filepath.Join(t.TempDir(), "kh"), "bogus")
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if store.Policy() != StrictAcceptNew {
		t.Errorf("非法策略应回落为 accept-new，实际 %s", store.Policy())
	}
}

// 已有 known_hosts 内容必须被保留，追加不得截断。
func TestKnownHostsAppendPreservesExistingContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")

	// 预置一条无关内容。
	pre := "# 手工维护的条目\n"
	if err := os.WriteFile(path, []byte(pre), 0o600); err != nil {
		t.Fatalf("预置内容失败: %v", err)
	}

	store, err := NewKnownHostStore(path, StrictAcceptNew)
	if err != nil {
		t.Fatalf("创建 known_hosts 失败: %v", err)
	}

	pub := genKeyPair(t)
	if err := store.Callback("")("10.0.0.6:22", testAddr(), pub); err != nil {
		t.Fatalf("接受未知主机失败: %v", err)
	}

	data, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(data), pre) {
		t.Errorf("已有内容不得被截断，实际:\n%s", data)
	}
}

// ---------------------------------------------------------------------------
// 老旧 sshd 算法兼容
// ---------------------------------------------------------------------------

// 开启 legacy 后必须包含老算法。
func TestApplyLegacyCompatAddsAlgorithms(t *testing.T) {
	cfg := &ssh.ClientConfig{}
	ApplyLegacyCompat(cfg, true)

	has := func(list []string, want string) bool {
		for _, v := range list {
			if v == want {
				return true
			}
		}
		return false
	}

	if !has(cfg.HostKeyAlgorithms, "ssh-rsa") {
		t.Errorf("HostKeyAlgorithms 应含 ssh-rsa")
	}
	if !has(cfg.KeyExchanges, "diffie-hellman-group14-sha1") {
		t.Errorf("KeyExchanges 应含 diffie-hellman-group14-sha1")
	}
	if !has(cfg.Ciphers, "aes128-cbc") {
		t.Errorf("Ciphers 应含 aes128-cbc")
	}
	if !has(cfg.MACs, "hmac-sha1") {
		t.Errorf("MACs 应含 hmac-sha1")
	}
}

// 关闭 legacy 时不得改动配置。
func TestApplyLegacyCompatDisabledIsNoop(t *testing.T) {
	cfg := &ssh.ClientConfig{}
	ApplyLegacyCompat(cfg, false)

	if len(cfg.HostKeyAlgorithms) != 0 ||
		len(cfg.KeyExchanges) != 0 ||
		len(cfg.Ciphers) != 0 ||
		len(cfg.MACs) != 0 {
		t.Errorf("legacy=false 时不应修改算法列表")
	}
}

// appendUnique 不得引入重复项。
func TestAppendUniqueNoDuplicates(t *testing.T) {
	base := []string{"a", "b"}
	got := appendUnique(base, "b", "c", "a", "d")

	if len(got) != 4 {
		t.Errorf("结果应去重，实际 %v", got)
	}
	seen := map[string]int{}
	for _, v := range got {
		seen[v]++
	}
	for k, n := range seen {
		if n > 1 {
			t.Errorf("项 %s 重复 %d 次", k, n)
		}
	}
}

// 回调签名：hostname 与 remote 参数类型必须匹配 ssh.HostKeyCallback。
var _ ssh.HostKeyCallback = func(hostname string, remote net.Addr, key ssh.PublicKey) error { return nil }
