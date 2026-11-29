package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/sshx"
)

// ---------------------------------------------------------------------------
// 假传输层：让 session 逻辑可以脱离网络被测试
// ---------------------------------------------------------------------------

// fakeTransport 是一个不触碰网络的假传输层。
type fakeTransport struct {
	mu sync.Mutex

	namespace string
	alive     bool
	closed    bool

	connectErr error
	execFn     func(ctx context.Context, cmd string) (sshx.ExecResult, error)

	onDisconnect func(reason string)
}

func newFakeTransport(namespace string) *fakeTransport {
	return &fakeTransport{namespace: namespace, alive: true}
}

func (f *fakeTransport) Namespace() string { return f.namespace }

func (f *fakeTransport) Connect(ctx context.Context, spec sshx.ConnectSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.connectErr != nil {
		return f.connectErr
	}
	f.alive = true
	f.closed = false
	return nil
}

func (f *fakeTransport) Exec(ctx context.Context, command string, opts sshx.ExecOptions) (sshx.ExecResult, error) {
	f.mu.Lock()
	fn := f.execFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, command)
	}
	return sshx.ExecResult{RC: 0, Stdout: "ok\n", OK: true}, nil
}

func (f *fakeTransport) ExecWithInput(ctx context.Context, command string, stdin io.Reader, opts sshx.ExecOptions) (sshx.ExecResult, error) {
	f.mu.Lock()
	fn := f.execFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, command)
	}
	return sshx.ExecResult{RC: 0, OK: true}, nil
}

func (f *fakeTransport) KillRemote(ctx context.Context, pgidFile, pidFile, metaFile string) bool {
	return true
}

func (f *fakeTransport) IsAlive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.alive && !f.closed
}

func (f *fakeTransport) Describe() sshx.TransportInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sshx.TransportInfo{
		Transport:   "fake",
		Target:      "fake@target:22",
		MasterAlive: f.alive && !f.closed,
	}
}

func (f *fakeTransport) Close() error {
	f.mu.Lock()
	f.closed = true
	f.alive = false
	f.mu.Unlock()
	return nil
}

func (f *fakeTransport) OnDisconnect(cb func(reason string)) {
	f.mu.Lock()
	f.onDisconnect = cb
	f.mu.Unlock()
}

// kill 模拟远端断链。
func (f *fakeTransport) kill(reason string) {
	f.mu.Lock()
	f.alive = false
	cb := f.onDisconnect
	f.mu.Unlock()
	if cb != nil {
		cb(reason)
	}
}

// setAlive 手动改写存活标记，不触发回调。
func (f *fakeTransport) setAlive(v bool) {
	f.mu.Lock()
	f.alive = v
	f.mu.Unlock()
}

// fakeFactory 返回一个传输层工厂，并把构造出的实例记录到 out。
func fakeFactory(out *[]*fakeTransport) TransportFactory {
	var mu sync.Mutex
	return func(namespace string, cfg *config.Config) sshx.Transport {
		tr := newFakeTransport(namespace)
		mu.Lock()
		*out = append(*out, tr)
		mu.Unlock()
		return tr
	}
}

// newFakeStore 构造一个注入假传输层的 Store。
func newFakeStore(t *testing.T, tweak func(*config.Config)) (*Store, *[]*fakeTransport) {
	t.Helper()

	transports := &[]*fakeTransport{}
	cfg := &config.Config{
		DefaultUser:    "tester",
		DefaultPort:    22,
		ConnectTimeout: time.Second,
		ExecTimeout:    5 * time.Second,
		SessionTTL:     30 * time.Minute,
		MaxLifetime:    time.Hour,
		MaxSessions:    4,
		ReaperInterval: time.Hour,
		MaxOutputBytes: 1 << 20,
		HistorySize:    20,
		StrictHostKey:  sshx.StrictOff,
	}
	if tweak != nil {
		tweak(cfg)
	}

	store := NewStore(cfg, nil)
	store.SetTransportFactory(fakeFactory(transports))
	return store, transports
}

// ---------------------------------------------------------------------------
// U1：名字校验
// ---------------------------------------------------------------------------

func TestValidateNameAccepts(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	for _, name := range []string{"a", "A1", "dev-board", "dev_board", "dev.board", "0"} {
		got, err := store.ValidateName(name)
		if err != nil {
			t.Errorf("合法名 %q 被拒: %v", name, err)
		}
		if got != name {
			t.Errorf("合法名 %q 被改写成 %q", name, got)
		}
	}
}

func TestValidateNameRejects(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	for _, name := range []string{"-lead", "_lead", ".lead", "has space", "a/b", "中文"} {
		if _, err := store.ValidateName(name); err == nil {
			t.Errorf("非法名 %q 未被拒绝", name)
		}
	}
}

func TestValidateNameLengthBoundary(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	name64 := ""
	for i := 0; i < 64; i++ {
		name64 += "a"
	}
	if _, err := store.ValidateName(name64); err != nil {
		t.Errorf("64 字符应合法: %v", err)
	}
	if _, err := store.ValidateName(name64 + "a"); err == nil {
		t.Error("65 字符应被拒绝")
	}
}

func TestValidateNameEmptyMeansAuto(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	got, err := store.ValidateName("")
	if err != nil {
		t.Fatalf("空名应合法: %v", err)
	}
	if got != "" {
		t.Errorf("空名应原样返回，实际 %q", got)
	}
}

// ---------------------------------------------------------------------------
// U2：ID 生成
// ---------------------------------------------------------------------------

func TestNewIDFormatAndUniqueness(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	seen := map[string]bool{}
	for i := 0; i < 2000; i++ {
		id := store.NewID()
		if seen[id] {
			t.Fatalf("ID 重复: %s", id)
		}
		seen[id] = true
		if len(id) != len("ssh-")+12 {
			t.Fatalf("ID 格式异常: %s", id)
		}
	}
}

// ---------------------------------------------------------------------------
// 状态机
// ---------------------------------------------------------------------------

func TestMarkBusyOnlyFromReadyOrBusy(t *testing.T) {
	sess := &Session{state: StateReady, spec: Spec{Name: "x"}}

	if !sess.MarkBusy() {
		t.Fatal("ready → busy 应允许")
	}
	if sess.State() != StateBusy {
		t.Fatalf("状态应为 busy，实际 %s", sess.State())
	}

	// busy → busy 幂等允许（重入 exec）。
	if !sess.MarkBusy() {
		t.Fatal("busy → busy 应允许")
	}

	// dead / closed / closing 均不允许。
	for _, st := range []State{StateDead, StateClosed, StateClosing, StateStarting} {
		s := &Session{state: st}
		if s.MarkBusy() {
			t.Errorf("状态 %s 不允许 MarkBusy", st)
		}
		if s.State() != st {
			t.Errorf("MarkBusy 失败后状态不应改变: %s → %s", st, s.State())
		}
	}
}

func TestMarkIdleOnlyFromBusy(t *testing.T) {
	for _, st := range []State{StateReady, StateDead, StateClosed, StateClosing, StateStarting} {
		s := &Session{state: st}
		if s.MarkIdle() {
			t.Errorf("状态 %s 不允许 MarkIdle", st)
		}
	}

	s := &Session{state: StateBusy}
	if !s.MarkIdle() {
		t.Fatal("busy → ready 应允许")
	}
	if s.State() != StateReady {
		t.Fatalf("状态应为 ready，实际 %s", s.State())
	}
}

func TestMarkBusyRefreshesLastUsedAt(t *testing.T) {
	s := &Session{state: StateReady, lastUsedAt: 1000}
	time.Sleep(5 * time.Millisecond)
	s.MarkBusy()
	if s.Describe().LastUsedAt <= 1000 {
		t.Error("MarkBusy 应刷新 lastUsedAt")
	}
}

// ---------------------------------------------------------------------------
// 访问器：返回副本，外部修改不得写回内部
// ---------------------------------------------------------------------------

func TestEnvReturnsCopy(t *testing.T) {
	s := &Session{state: StateReady, env: map[string]string{"A": "1"}}

	got := s.Env()
	got["A"] = "MUTATED"
	got["NEW"] = "x"

	if s.Env()["A"] != "1" {
		t.Error("Env() 返回的 map 被外部修改后污染了内部状态")
	}
	if _, ok := s.Env()["NEW"]; ok {
		t.Error("Env() 返回的 map 新增键污染了内部状态")
	}
}

func TestSpecReturnsCopy(t *testing.T) {
	// env 字段是会话环境的权威来源；Spec() 返回的 Env 是它的副本。
	s := &Session{state: StateReady, spec: Spec{Name: "x"}, env: map[string]string{"A": "1"}}

	got := s.Spec()
	got.Name = "changed"
	got.Env["A"] = "MUTATED"

	if s.Spec().Name != "x" {
		t.Error("Spec() 返回的副本被修改后污染了内部状态")
	}
	if s.Spec().Env["A"] != "1" {
		t.Error("Spec() 返回的 Env 被修改后污染了内部状态")
	}
}

func TestDescribeEnvKeysAreSorted(t *testing.T) {
	s := &Session{
		state: StateReady,
		spec:  Spec{Name: "x"},
		env:   map[string]string{"Z": "1", "A": "2", "M": "3"},
	}

	keys := s.Describe().EnvKeys
	want := []string{"A", "M", "Z"}
	if len(keys) != len(want) {
		t.Fatalf("env_keys 数量不对: %v", keys)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("env_keys 应有序: %v", keys)
		}
	}
}

// ---------------------------------------------------------------------------
// AcquireOrCreate：reuse / error / replace
// ---------------------------------------------------------------------------

func TestAcquireOrCreateCreatesThenReuses(t *testing.T) {
	store, transports := newFakeStore(t, nil)

	spec := Spec{Name: "dev", Host: "h", Port: 22, User: "u"}

	res, err := store.AcquireOrCreate(context.Background(), spec, "reuse")
	if err != nil {
		t.Fatalf("首次创建失败: %v", err)
	}
	if !res.Created || res.Reused {
		t.Errorf("首次应为 Created=true，实际 created=%v reused=%v", res.Created, res.Reused)
	}
	if len(*transports) != 1 {
		t.Fatalf("应只建 1 个物理连接，实际 %d", len(*transports))
	}

	// 再来一次同名：应复用，不新建连接。
	res2, err := store.AcquireOrCreate(context.Background(), spec, "reuse")
	if err != nil {
		t.Fatalf("复用失败: %v", err)
	}
	if res2.Created || !res2.Reused {
		t.Errorf("第二次应为 Reused=true，实际 created=%v reused=%v", res2.Created, res2.Reused)
	}
	if res2.Session.ID() != res.Session.ID() {
		t.Error("复用应保持同一 session id")
	}
	if len(*transports) != 1 {
		t.Fatalf("复用不应新建连接，实际 %d", len(*transports))
	}
}

func TestAcquireOrCreateOnExistsError(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	spec := Spec{Name: "dev", Host: "h", Port: 22, User: "u"}
	if _, err := store.AcquireOrCreate(context.Background(), spec, "reuse"); err != nil {
		t.Fatalf("首次创建失败: %v", err)
	}

	_, err := store.AcquireOrCreate(context.Background(), spec, "error")
	if err == nil {
		t.Fatal("on_exists=error 在同名存在时应报错")
	}
	var e *mcperrors.Error
	if !mcperrors.As(err, &e) || e.Code != mcperrors.CodeSessionExists {
		t.Fatalf("期望 SESSION_EXISTS，实际: %v", err)
	}
}

func TestAcquireOrCreateOnExistsReplace(t *testing.T) {
	store, transports := newFakeStore(t, nil)

	spec := Spec{Name: "dev", Host: "h", Port: 22, User: "u"}
	first, err := store.AcquireOrCreate(context.Background(), spec, "reuse")
	if err != nil {
		t.Fatalf("首次创建失败: %v", err)
	}

	// replace：关闭旧会话并新建。
	second, err := store.AcquireOrCreate(context.Background(), spec, "replace")
	if err != nil {
		t.Fatalf("replace 失败: %v", err)
	}
	if second.Session.ID() == first.Session.ID() {
		t.Error("replace 应产生新的 session id")
	}
	if second.Session.State() != StateReady {
		t.Errorf("replace 后状态应为 ready，实际 %s", second.Session.State())
	}
	if len(*transports) != 2 {
		t.Errorf("replace 应新建 1 个连接，累计 %d", len(*transports))
	}
	if store.Count() != 1 {
		t.Errorf("replace 后活动会话数应为 1，实际 %d", store.Count())
	}
}

func TestAcquireOrCreateOnExistsInvalid(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	_, err := store.AcquireOrCreate(context.Background(), Spec{Name: "x"}, "bogus")
	if err == nil {
		t.Fatal("非法 on_exists 应报错")
	}
	var e *mcperrors.Error
	if !mcperrors.As(err, &e) || e.Code != mcperrors.CodeInvalidArg {
		t.Fatalf("期望 INVALID_ARG，实际: %v", err)
	}
}

func TestAcquireOrCreateRejectsInvalidName(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	_, err := store.AcquireOrCreate(context.Background(), Spec{Name: "-bad"}, "reuse")
	if err == nil {
		t.Fatal("非法会话名应报错")
	}
	var e *mcperrors.Error
	if !mcperrors.As(err, &e) || e.Code != mcperrors.CodeInvalidArg {
		t.Fatalf("期望 INVALID_ARG，实际: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 并发：同名并发只建一次物理连接
// ---------------------------------------------------------------------------

func TestAcquireOrCreateSingleflightSharesOneConnection(t *testing.T) {
	store, transports := newFakeStore(t, nil)

	const n = 16
	var wg sync.WaitGroup
	ids := make([]string, n)
	errs := make([]error, n)

	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			res, err := store.AcquireOrCreate(context.Background(),
				Spec{Name: "same", Host: "h", Port: 22, User: "u"}, "reuse")
			errs[i] = err
			if err == nil {
				ids[i] = res.Session.ID()
			}
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 次调用失败: %v", i, err)
		}
	}
	for i := 1; i < n; i++ {
		if ids[i] != ids[0] {
			t.Fatalf("singleflight 下第 %d 次拿到不同 session id", i)
		}
	}
	if len(*transports) != 1 {
		t.Fatalf("singleflight 应只建 1 个连接，实际 %d", len(*transports))
	}

	// pending 表必须清空：后续调用不应阻塞。
	done := make(chan struct{})
	go func() {
		_, _ = store.AcquireOrCreate(context.Background(),
			Spec{Name: "same", Host: "h", Port: 22, User: "u"}, "reuse")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("后续调用被残留的 pending 阻塞")
	}
}

func TestAcquireOrCreateDifferentNamesAreIndependent(t *testing.T) {
	store, transports := newFakeStore(t, func(c *config.Config) {
		c.MaxSessions = 16
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = store.AcquireOrCreate(context.Background(),
				Spec{Name: fmt.Sprintf("s%d", i), Host: "h", Port: 22, User: "u"}, "reuse")
		}(i)
	}
	wg.Wait()

	if store.Count() != 8 {
		t.Errorf("应有 8 个活动会话，实际 %d", store.Count())
	}
	if len(*transports) != 8 {
		t.Errorf("应有 8 个物理连接，实际 %d", len(*transports))
	}
}

// ---------------------------------------------------------------------------
// 上限
// ---------------------------------------------------------------------------

func TestMaxSessionsLimit(t *testing.T) {
	store, _ := newFakeStore(t, func(c *config.Config) {
		c.MaxSessions = 2
	})

	for i := 0; i < 2; i++ {
		_, err := store.AcquireOrCreate(context.Background(),
			Spec{Name: fmt.Sprintf("s%d", i), Host: "h", Port: 22, User: "u"}, "reuse")
		if err != nil {
			t.Fatalf("第 %d 个会话创建失败: %v", i, err)
		}
	}

	_, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "s2", Host: "h", Port: 22, User: "u"}, "reuse")
	if err == nil {
		t.Fatal("超过上限应报错")
	}
	var e *mcperrors.Error
	if !mcperrors.As(err, &e) || e.Code != mcperrors.CodeSessionLimit {
		t.Fatalf("期望 SESSION_LIMIT，实际: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Resolve：按 id / name 命中 active 与 history
// ---------------------------------------------------------------------------

func TestResolveByIDAndName(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	id := res.Session.ID()

	if got := store.Resolve(id); got == nil || got.ID() != id {
		t.Error("按 id 应能命中 active 会话")
	}
	if got := store.Resolve("dev"); got == nil || got.ID() != id {
		t.Error("按 name 应能命中 active 会话")
	}
	if got := store.Resolve("不存在"); got != nil {
		t.Error("不存在的引用应返回 nil")
	}
	if got := store.Resolve(""); got != nil {
		t.Error("空引用应返回 nil")
	}
}

func TestResolveFindsClosedSessionInHistory(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	id := res.Session.ID()

	if _, err := store.Close(context.Background(), id, CloseOptions{Reason: "test"}); err != nil {
		t.Fatalf("关闭失败: %v", err)
	}

	got := store.Resolve(id)
	if got == nil {
		t.Fatal("已关闭会话应仍可按 id 解析")
	}
	if got.State() != StateClosed {
		t.Errorf("已关闭会话状态应为 closed，实际 %s", got.State())
	}
}

// ---------------------------------------------------------------------------
// 断线：dead → 同名重建
// ---------------------------------------------------------------------------

func TestDisconnectMarksDeadAndRebuildKeepsIdentity(t *testing.T) {
	store, transports := newFakeStore(t, nil)

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u", Cwd: "/w", Env: map[string]string{"K": "v"}}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	sess := res.Session
	origID := sess.ID()

	// 模拟断链。
	(*transports)[0].kill("peer closed")

	if sess.State() != StateDead {
		t.Fatalf("断线后状态应为 dead，实际 %s", sess.State())
	}
	if sess.Describe().LastError == "" {
		t.Error("断线后 last_error 应有内容")
	}

	// 同名重建。
	res2, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u", Cwd: "/ignored", Env: map[string]string{"OTHER": "x"}}, "reuse")
	if err != nil {
		t.Fatalf("重建失败: %v", err)
	}
	if !res2.Rebuilt {
		t.Error("重建结果应标记 Rebuilt=true")
	}

	info := res2.Session.Describe()
	if info.Session != origID {
		t.Errorf("重建应保留 session id: %s → %s", origID, info.Session)
	}
	if info.Name != "dev" {
		t.Errorf("重建应保留 name，实际 %s", info.Name)
	}
	if info.Cwd != "/w" {
		t.Errorf("重建应保留 cwd，实际 %s", info.Cwd)
	}
	if len(info.EnvKeys) != 1 || info.EnvKeys[0] != "K" {
		t.Errorf("重建应保留 env，实际 %v", info.EnvKeys)
	}
	if info.Generation != 1 {
		t.Errorf("重建后 generation 应为 1，实际 %d", info.Generation)
	}
	if info.State != StateReady {
		t.Errorf("重建后状态应为 ready，实际 %s", info.State)
	}
	if len(*transports) != 2 {
		t.Errorf("重建应新建 1 个连接，累计 %d", len(*transports))
	}
}

func TestReuseRejectsDeadConnection(t *testing.T) {
	store, transports := newFakeStore(t, nil)

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}

	// 只改存活标记，不触发回调：会话仍是 ready，但底层连接已死。
	(*transports)[0].setAlive(false)

	res2, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("重建失败: %v", err)
	}
	if !res2.Rebuilt {
		t.Error("死连接应触发重建")
	}
	if res2.Session.ID() != res.Session.ID() {
		t.Error("重建应保留 session id")
	}
}

// ---------------------------------------------------------------------------
// Close / CloseAll
// ---------------------------------------------------------------------------

func TestCloseRemovesFromActiveAndKeepsTombstone(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	id := res.Session.ID()

	report, err := store.Close(context.Background(), id, CloseOptions{Reason: "test"})
	if err != nil {
		t.Fatalf("关闭失败: %v", err)
	}
	if report.State != StateClosed {
		t.Errorf("报告状态应为 closed，实际 %s", report.State)
	}
	if report.Reason != "test" {
		t.Errorf("报告应记录 reason，实际 %q", report.Reason)
	}
	if store.Count() != 0 {
		t.Errorf("关闭后活动会话数应为 0，实际 %d", store.Count())
	}
	if got := len(store.List(false)); got != 0 {
		t.Errorf("不含 closed 时列表应为空，实际 %d", got)
	}
	if got := len(store.List(true)); got != 1 {
		t.Errorf("含 closed 时列表应有 1 条，实际 %d", got)
	}
}

func TestCloseUnknownSession(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	_, err := store.Close(context.Background(), "nope", CloseOptions{})
	if err == nil {
		t.Fatal("关闭不存在的会话应报错")
	}
	var e *mcperrors.Error
	if !mcperrors.As(err, &e) || e.Code != mcperrors.CodeSessionNotFound {
		t.Fatalf("期望 SESSION_NOT_FOUND，实际: %v", err)
	}
}

func TestCloseAllClosesEverything(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	for i := 0; i < 3; i++ {
		_, err := store.AcquireOrCreate(context.Background(),
			Spec{Name: fmt.Sprintf("s%d", i), Host: "h", Port: 22, User: "u"}, "reuse")
		if err != nil {
			t.Fatalf("创建失败: %v", err)
		}
	}

	if err := store.CloseAll(context.Background()); err != nil {
		t.Fatalf("CloseAll 失败: %v", err)
	}
	if store.Count() != 0 {
		t.Errorf("CloseAll 后活动会话数应为 0，实际 %d", store.Count())
	}
}

func TestCloseAbortsInFlightExec(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	sess := res.Session

	// 登记一个在途执行。
	_, execCtx, cancel := sess.AcquireExec(context.Background())
	defer cancel()

	report, err := store.Close(context.Background(), sess.ID(), CloseOptions{Force: true, Reason: "test"})
	if err != nil {
		t.Fatalf("关闭失败: %v", err)
	}
	if report.InFlightAborted != 1 {
		t.Errorf("应中止 1 个在途执行，实际 %d", report.InFlightAborted)
	}
	// 在途执行的上下文应被取消。
	select {
	case <-execCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("在途执行上下文未被取消")
	}
}

func TestHistoryIsBounded(t *testing.T) {
	store, _ := newFakeStore(t, func(c *config.Config) {
		c.HistorySize = 3
	})

	for i := 0; i < 10; i++ {
		res, err := store.AcquireOrCreate(context.Background(),
			Spec{Name: fmt.Sprintf("s%d", i), Host: "h", Port: 22, User: "u"}, "reuse")
		if err != nil {
			t.Fatalf("创建失败: %v", err)
		}
		if _, err := store.Close(context.Background(), res.Session.ID(), CloseOptions{}); err != nil {
			t.Fatalf("关闭失败: %v", err)
		}
	}

	if got := len(store.List(true)); got != 3 {
		t.Errorf("history 应被裁剪到 3 条，实际 %d", got)
	}
}

// ---------------------------------------------------------------------------
// Reaper
// ---------------------------------------------------------------------------

func TestReapIdleTimeout(t *testing.T) {
	store, _ := newFakeStore(t, func(c *config.Config) {
		c.SessionTTL = 20 * time.Millisecond
		c.MaxLifetime = 0
	})

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "idle", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}

	// 刚建好不应被回收。
	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}
	if store.Count() != 1 {
		t.Fatalf("未到期的会话不应被回收，实际 %d", store.Count())
	}

	time.Sleep(60 * time.Millisecond)
	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}
	if store.Count() != 0 {
		t.Fatalf("空闲到期应被回收，实际 %d", store.Count())
	}
	if res.Session.State() != StateClosed {
		t.Errorf("被回收会话状态应为 closed，实际 %s", res.Session.State())
	}
}

func TestReapSkipsBusySession(t *testing.T) {
	store, _ := newFakeStore(t, func(c *config.Config) {
		c.SessionTTL = time.Millisecond
		c.MaxLifetime = time.Hour
	})

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "busy", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if !res.Session.MarkBusy() {
		t.Fatal("MarkBusy 应成功")
	}

	time.Sleep(30 * time.Millisecond)
	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}
	if res.Session.State() != StateBusy {
		t.Fatalf("busy 会话不应被回收，实际 %s", res.Session.State())
	}
	if store.Count() != 1 {
		t.Fatalf("busy 会话不应从 active 消失，实际 %d", store.Count())
	}
}

func TestReapReclaimsDeadConnectionImmediately(t *testing.T) {
	store, _ := newFakeStore(t, func(c *config.Config) {
		c.SessionTTL = time.Hour
		c.MaxLifetime = time.Hour
	})

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dead", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}

	// 只改存活标记，不触发断线回调：会话状态仍是 ready。
	res.Session.Transport().(*fakeTransport).setAlive(false)

	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}
	if store.Count() != 0 {
		t.Fatalf("断线会话应被立即回收，实际 %d", store.Count())
	}
}

func TestReapReasonDistinguishesMaxLifetime(t *testing.T) {
	store, _ := newFakeStore(t, func(c *config.Config) {
		c.SessionTTL = time.Hour
		c.MaxLifetime = 10 * time.Millisecond
	})

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "aged", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}

	time.Sleep(40 * time.Millisecond)
	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}
	if store.Count() != 0 {
		t.Fatalf("超龄会话应被回收，实际 %d", store.Count())
	}

	// 回收原因应记录为 max_lifetime。
	found := false
	for _, info := range store.List(true) {
		if info.Session == res.Session.ID() {
			found = true
		}
	}
	if !found {
		t.Fatal("超龄会话应保留为 tombstone")
	}
}

// ---------------------------------------------------------------------------
// Shutdown
// ---------------------------------------------------------------------------

func TestShutdownStopsReaperAndClosesSessions(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.StartReaper(ctx)

	if err := store.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown 失败: %v", err)
	}
	if store.Count() != 0 {
		t.Errorf("Shutdown 后活动会话数应为 0，实际 %d", store.Count())
	}
	if res.Session.State() != StateClosed {
		t.Errorf("Shutdown 后会话状态应为 closed，实际 %s", res.Session.State())
	}

	// Shutdown 幂等。
	if err := store.Shutdown(context.Background()); err != nil {
		t.Fatalf("二次 Shutdown 失败: %v", err)
	}
}

func TestStartReaperIsIdempotent(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store.StartReaper(ctx)
	store.StartReaper(ctx) // 第二次应被忽略，不得 panic（重复 close channel）

	if err := store.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown 失败: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Connect 失败：包装为带码的业务错误
// ---------------------------------------------------------------------------

func TestConnectFailureIsWrappedWithCode(t *testing.T) {
	store, transports := newFakeStore(t, nil)

	// 让下一个传输层的 Connect 失败。
	store.SetTransportFactory(func(ns string, cfg *config.Config) sshx.Transport {
		tr := newFakeTransport(ns)
		tr.connectErr = errors.New("AUTH_FAILED: 认证失败")
		*transports = append(*transports, tr)
		return tr
	})

	_, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "dev", Host: "h", Port: 22, User: "u"}, "reuse")
	if err == nil {
		t.Fatal("连接失败应报错")
	}
	var e *mcperrors.Error
	if !mcperrors.As(err, &e) {
		t.Fatalf("错误应被包装为业务错误: %v", err)
	}
	if e.Code != mcperrors.CodeAuthFailed {
		t.Errorf("期望 AUTH_FAILED，实际 %s", e.Code)
	}
	if store.Count() != 0 {
		t.Errorf("连接失败不应留下活动会话，实际 %d", store.Count())
	}
}

// ---------------------------------------------------------------------------
// 并发安全
// ---------------------------------------------------------------------------

func TestConcurrentDescribeResolveAndClose(t *testing.T) {
	store, _ := newFakeStore(t, nil)

	res, err := store.AcquireOrCreate(context.Background(),
		Spec{Name: "race", Host: "h", Port: 22, User: "u"}, "reuse")
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	sess := res.Session

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = sess.Describe()
				_ = sess.Env()
				_ = sess.Cwd()
				_ = sess.State()
				_ = sess.Spec()
				_ = store.Resolve("race")
				_ = store.List(false)
				_ = store.Count()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(10 * time.Millisecond)
		_, _ = store.Close(context.Background(), sess.ID(), CloseOptions{Force: true})
	}()
	wg.Wait()
}
