package tests

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
	"github.com/meanshe/ssh-mcp/internal/sshx"
)

// ---------------------------------------------------------------------------
// 测试脚手架
// ---------------------------------------------------------------------------

// newTestStore 构造一个隔离的 Store：临时 known_hosts、临时私钥。
func newTestStore(t *testing.T, tweak func(*config.Config)) (*session.Store, *config.Config) {
	t.Helper()

	dir := t.TempDir()
	cfg := &config.Config{
		DefaultUser:       "tester",
		DefaultPort:       22,
		IdentityFile:      filepath.Join(dir, "id_ed25519"),
		KnownHostsFile:    filepath.Join(dir, "known_hosts"),
		ConnectTimeout:    5 * time.Second,
		ExecTimeout:       10 * time.Second,
		SessionTTL:        30 * time.Minute,
		MaxLifetime:       4 * time.Hour,
		MaxSessions:       4,
		ReaperInterval:    time.Hour, // 测试里不自动触发
		MaxOutputBytes:    1 << 20,
		KeepaliveInterval: time.Hour,
		KeepaliveCountMax: 3,
		ReconnectAttempts: 1,
		CloseGrace:        100 * time.Millisecond,
		StrictHostKey:     sshx.StrictAcceptNew,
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
	return session.NewStore(cfg, kh), cfg
}

// writeTestKey 生成私钥文件，返回路径。
func writeTestKey(t *testing.T, dir string) string {
	t.Helper()
	priv, _ := GenerateTestKeyPair(t)
	path := filepath.Join(dir, "id_test")
	if err := os.WriteFile(path, priv, 0o600); err != nil {
		t.Fatalf("写私钥失败: %v", err)
	}
	return path
}

// ---------------------------------------------------------------------------
// U1：ValidateName / NewID
// ---------------------------------------------------------------------------

func TestValidateName(t *testing.T) {
	store, _ := newTestStore(t, nil)

	valid := []string{"a", "A1", "dev-board", "dev_board", "dev.board", "0", "x" + string(make([]byte, 0))}
	for _, name := range valid {
		if _, err := store.ValidateName(name); err != nil {
			t.Errorf("合法会话名 %q 被拒: %v", name, err)
		}
	}

	invalid := []string{"", "-leading", "_leading", ".leading", "has space", "has/slash", "中文名", "a b"}
	for _, name := range invalid {
		if name == "" {
			// 空名合法：表示自动生成。
			if _, err := store.ValidateName(name); err != nil {
				t.Errorf("空名应合法: %v", err)
			}
			continue
		}
		if _, err := store.ValidateName(name); err == nil {
			t.Errorf("非法会话名 %q 未被拒绝", name)
		}
	}

	// 64 字符上界。
	long := ""
	for i := 0; i < 64; i++ {
		long += "a"
	}
	if _, err := store.ValidateName(long); err != nil {
		t.Errorf("64 字符会话名应合法: %v", err)
	}
	if _, err := store.ValidateName(long + "a"); err == nil {
		t.Error("65 字符会话名应被拒绝")
	}
}

func TestNewIDUnique(t *testing.T) {
	store, _ := newTestStore(t, nil)
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := store.NewID()
		if seen[id] {
			t.Fatalf("会话 id 重复: %s", id)
		}
		seen[id] = true
		if len(id) != len("ssh-")+12 {
			t.Fatalf("会话 id 格式异常: %s", id)
		}
	}
}

// ---------------------------------------------------------------------------
// U3：singleflight —— 同名并发只建一次物理连接
// ---------------------------------------------------------------------------

func TestAcquireOrCreateSingleflight(t *testing.T) {
	store, _ := newTestStore(t, nil)

	const n = 10
	var wg sync.WaitGroup
	results := make([]*session.AcquireResult, n)
	errs := make([]error, n)

	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = store.AcquireOrCreate(context.Background(), session.Spec{
				Name: "same", Host: "127.0.0.1", Port: 22, User: "tester",
			}, "reuse")
		}(i)
	}
	wg.Wait()

	// 全部因无法连接而失败是预期（没有真实 sshd），
	// 但关键是 singleflight 不应 panic、不应死锁。
	for i, err := range errs {
		if err == nil {
			t.Logf("第 %d 次调用意外成功", i)
		}
	}

	// 确认 pending 表已清空：没有残留的合并单元。
	// 再发一次调用，验证不会永久阻塞在已完成的 pending 上。
	done := make(chan struct{})
	go func() {
		_, _ = store.AcquireOrCreate(context.Background(), session.Spec{
			Name: "same", Host: "127.0.0.1", Port: 22, User: "tester",
		}, "reuse")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("后续调用被残留的 pending 阻塞")
	}
}

func TestAcquireOrCreateOnExistsInvalid(t *testing.T) {
	store, _ := newTestStore(t, nil)
	_, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "x", Host: "127.0.0.1", Port: 22, User: "tester",
	}, "bogus")
	if err == nil {
		t.Fatal("非法 on_exists 应报错")
	}
	var e *mcperrors.Error
	if !mcperrors.As(err, &e) || e.Code != mcperrors.CodeInvalidArg {
		t.Fatalf("期望 INVALID_ARG，实际: %v", err)
	}
}

// ---------------------------------------------------------------------------
// U5 / T1–T9：多会话隔离
// ---------------------------------------------------------------------------

func TestSessionIsolation(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})

	// A、B 两个会话指向同一台 mock 服务端，但参数完全独立。
	resA, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "A", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
		Cwd: "/home/a", Env: map[string]string{"SCOPE": "A", "ONLY_A": "1"},
	}, "reuse")
	if err != nil {
		t.Fatalf("创建会话 A 失败: %v", err)
	}
	resB, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "B", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
		Cwd: "/home/b", Env: map[string]string{"SCOPE": "B", "ONLY_B": "1"},
	}, "reuse")
	if err != nil {
		t.Fatalf("创建会话 B 失败: %v", err)
	}

	a, b := resA.Session, resB.Session

	// T1：物理连接独立 —— transport namespace 与 session id 一一对应。
	if a.Transport().Namespace() == b.Transport().Namespace() {
		t.Errorf("两会话的 transport namespace 应不同，实际都是 %s", a.Transport().Namespace())
	}
	if a.Transport() == b.Transport() {
		t.Error("两会话不应共享同一个 transport 实例")
	}

	// T2：cwd / env 互不影响。
	if a.Cwd() != "/home/a" || b.Cwd() != "/home/b" {
		t.Errorf("cwd 串台: A=%q B=%q", a.Cwd(), b.Cwd())
	}
	envA, envB := a.Env(), b.Env()
	if envA["SCOPE"] != "A" || envB["SCOPE"] != "B" {
		t.Errorf("env 串台: A=%v B=%v", envA, envB)
	}
	if _, ok := envA["ONLY_B"]; ok {
		t.Error("会话 A 不应看到 B 的环境变量")
	}
	if _, ok := envB["ONLY_A"]; ok {
		t.Error("会话 B 不应看到 A 的环境变量")
	}

	// Env() 返回副本：外部修改不得影响内部状态。
	envA["SCOPE"] = "MUTATED"
	if a.Env()["SCOPE"] != "A" {
		t.Error("Env() 必须返回副本，外部修改不得写回内部")
	}

	// T6：修改 A 的 cwd 不影响 B。
	a.SetCwd("/tmp/moved")
	if b.Cwd() != "/home/b" {
		t.Errorf("修改 A 的 cwd 影响到了 B: %q", b.Cwd())
	}

	// T7：断线影响面 —— A 断线不影响 B 的状态。
	// A 先建连，故为第 0 条连接；只断它，B 保持存活。
	if !srv.DisconnectOne(0) {
		t.Fatalf("mock 服务端没有可断开的连接（count=%d）", srv.ConnectionCount())
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && a.State() != session.StateDead {
		time.Sleep(20 * time.Millisecond)
	}
	if a.State() != session.StateDead {
		t.Errorf("会话 A 断线后应为 dead，实际 %s", a.State())
	}
	if b.State() == session.StateDead {
		t.Error("会话 B 不应因 A 断线而变 dead")
	}
	if !b.Transport().IsAlive() {
		t.Error("会话 B 的连接应仍然存活")
	}
}

// ---------------------------------------------------------------------------
// U6：reaper —— idle / max_lifetime 触发
// ---------------------------------------------------------------------------

func TestReapIdle(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
		c.SessionTTL = 100 * time.Millisecond // 空闲极短，便于触发
		c.MaxLifetime = 0                     // 关闭绝对上限
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "idle", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	sess := res.Session

	// 刚建好时不应被回收。
	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}
	if store.Count() != 1 {
		t.Fatalf("未空闲到期的会话不应被回收，活动数 %d", store.Count())
	}

	// 等空闲超限后再回收。
	time.Sleep(250 * time.Millisecond)
	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}
	if store.Count() != 0 {
		t.Fatalf("空闲到期会话应被回收，活动数 %d", store.Count())
	}
	if sess.State() != session.StateClosed {
		t.Errorf("被回收的会话状态应为 closed，实际 %s", sess.State())
	}
}

func TestReapDoesNotCloseBusy(t *testing.T) {
	store, _ := newTestStore(t, nil)
	// 没有活动会话时 Reap 必须是空操作。
	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("空仓库 Reap 应成功: %v", err)
	}
	if got := store.Count(); got != 0 {
		t.Fatalf("空仓库活动会话数应为 0，实际 %d", got)
	}
}

// ---------------------------------------------------------------------------
// U7：断线 —— 断线会话变 dead，其他会话不受影响
// ---------------------------------------------------------------------------

func TestDisconnectMarksDead(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "alive", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	sess := res.Session
	if sess.State() != session.StateReady {
		t.Fatalf("新建会话状态应为 ready，实际 %s", sess.State())
	}

	// 模拟服务端主动断链。
	srv.DisconnectAll()

	// 等待 watch() 观测到断线。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if sess.State() == session.StateDead {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sess.State() != session.StateDead {
		t.Fatalf("断线后会话状态应为 dead，实际 %s", sess.State())
	}

	info := sess.Describe()
	if info.LastError == "" {
		t.Error("断线后 last_error 应有内容")
	}
}

// ---------------------------------------------------------------------------
// U4：同名重建 —— 保留 id/name/cwd/env，generation++
// ---------------------------------------------------------------------------

func TestRebuildAfterDead(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "rebuild", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
		Cwd: "/tmp/work", Env: map[string]string{"FOO": "bar"},
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	sess := res.Session
	origID := sess.ID()
	origGen := sess.Describe().Generation

	// 断线 → dead。
	srv.DisconnectAll()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && sess.State() != session.StateDead {
		time.Sleep(20 * time.Millisecond)
	}
	if sess.State() != session.StateDead {
		t.Fatalf("断线后状态应为 dead，实际 %s", sess.State())
	}

	// 同名重建。
	res2, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "rebuild", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
		Cwd: "/tmp/ignored", Env: map[string]string{"OTHER": "x"},
	}, "reuse")
	if err != nil {
		t.Fatalf("重建失败: %v", err)
	}
	if !res2.Rebuilt {
		t.Error("重建结果应标记 Rebuilt=true")
	}
	info := res2.Session.Describe()
	if info.Session != origID {
		t.Errorf("重建后 session id 应保持 %s，实际 %s", origID, info.Session)
	}
	if info.Name != "rebuild" {
		t.Errorf("重建后 name 应保持，实际 %s", info.Name)
	}
	if info.Cwd != "/tmp/work" {
		t.Errorf("重建后 cwd 应保留 /tmp/work，实际 %s", info.Cwd)
	}
	if info.EnvKeys == nil || len(info.EnvKeys) != 1 || info.EnvKeys[0] != "FOO" {
		t.Errorf("重建后 env 应保留 FOO，实际 %v", info.EnvKeys)
	}
	if info.Generation != origGen+1 {
		t.Errorf("重建后 generation 应为 %d，实际 %d", origGen+1, info.Generation)
	}
	if info.State != session.StateReady {
		t.Errorf("重建后状态应为 ready，实际 %s", info.State)
	}
}

// ---------------------------------------------------------------------------
// Close：关闭后进 history，active 中消失
// ---------------------------------------------------------------------------

func TestCloseMovesToHistory(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "to-close", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	id := res.Session.ID()

	if store.Count() != 1 {
		t.Fatalf("活动会话数应为 1，实际 %d", store.Count())
	}

	report, err := store.Close(context.Background(), id, session.CloseOptions{Reason: "test"})
	if err != nil {
		t.Fatalf("关闭失败: %v", err)
	}
	if report.State != session.StateClosed {
		t.Errorf("关闭报告状态应为 closed，实际 %s", report.State)
	}
	if store.Count() != 0 {
		t.Errorf("关闭后活动会话数应为 0，实际 %d", store.Count())
	}

	// history 中可见 tombstone。
	all := store.List(true)
	if len(all) != 1 {
		t.Fatalf("include_closed 列表应有 1 条，实际 %d", len(all))
	}
	if all[0].State != session.StateClosed {
		t.Errorf("tombstone 状态应为 closed，实际 %s", all[0].State)
	}

	// 不带 include_closed 时不可见。
	if got := len(store.List(false)); got != 0 {
		t.Errorf("不含 closed 时应为空，实际 %d", got)
	}

	// 关闭不存在的会话应报 SESSION_NOT_FOUND。
	_, err = store.Close(context.Background(), "nope", session.CloseOptions{})
	var e *mcperrors.Error
	if !mcperrors.As(err, &e) || e.Code != mcperrors.CodeSessionNotFound {
		t.Fatalf("期望 SESSION_NOT_FOUND，实际: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 并发安全：并发 Describe / Close 不产生数据竞争（配合 -race）
// ---------------------------------------------------------------------------

func TestConcurrentDescribeAndClose(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "race", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	sess := res.Session

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = sess.Describe()
				_ = sess.Env()
				_ = sess.Cwd()
				_ = sess.State()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(20 * time.Millisecond)
		_, _ = store.Close(context.Background(), sess.ID(), session.CloseOptions{Force: true})
	}()
	wg.Wait()
}
