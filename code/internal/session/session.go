// Package session 实现 SSH 会话的生命周期管理：状态机、复用、隔离、超时与回收。
//
// 本包单向依赖 internal/sshx，不依赖 MCP SDK，因此可被普通 testing 直接测试。
package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/sshx"
)

// State 会话状态机取值。
type State string

const (
	StateStarting State = "starting"
	StateReady    State = "ready"
	StateBusy     State = "busy"
	StateDead     State = "dead"
	StateClosing  State = "closing"
	StateClosed   State = "closed"
)

// nameRE 是会话名校验规则：字母数字开头，可含 _ . -，最长 64 字符。
var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.\-]{0,63}$`)

// Spec 一次会话的连接与策略参数。
type Spec struct {
	Name           string // 复用键；空则自动生成
	Host           string
	Port           int
	User           string
	IdentityFile   string            // 私钥路径
	Cwd            string            // 初始工作目录
	Env            map[string]string // 会话级环境变量
	ConnectTimeout time.Duration
	IdleTTL        time.Duration
	StrictHostKey  string // accept-new | strict | off
	LegacyCompat   bool   // 老旧 sshd 算法兼容开关
	HostKeyAlias   string // known_hosts 记录键别名，来自 ssh_config
}

// ConnectSpec 把会话参数投影成传输层需要的连接参数。
func (s Spec) ConnectSpec() sshx.ConnectSpec {
	return sshx.ConnectSpec{
		Host:           s.Host,
		Port:           s.Port,
		User:           s.User,
		IdentityFile:   s.IdentityFile,
		ConnectTimeout: s.ConnectTimeout,
		StrictHostKey:  s.StrictHostKey,
		LegacyCompat:   s.LegacyCompat,
		HostKeyAlias:   s.HostKeyAlias,
	}
}

// CommandResult 单次命令执行结果（= sshx.ExecResult 的别名）。
type CommandResult = sshx.ExecResult

// Info 是 Describe() 返回的会话快照，字段名与 JSON 边界一致（snake_case）。
type Info struct {
	Session     string   `json:"session"`
	Name        string   `json:"name"`
	Target      string   `json:"target"`
	State       State    `json:"state"`
	Transport   string   `json:"transport"`
	Generation  int      `json:"generation"`
	Cwd         string   `json:"cwd"`
	EnvKeys     []string `json:"env_keys"`
	ExecCount   int      `json:"exec_count"`
	CreatedAt   int64    `json:"created_at"`
	LastUsedAt  int64    `json:"last_used_at"`
	IdleS       int64    `json:"idle_s"`
	MasterAlive bool     `json:"master_alive"`
	LastError   string   `json:"last_error"`
	Reused      bool     `json:"reused"`
}

// CloseReport 是关闭会话后的事实报告。
type CloseReport struct {
	Session         string   `json:"session"`
	Name            string   `json:"name"`
	Released        []string `json:"released"`
	State           State    `json:"state"`
	Reason          string   `json:"reason"`
	InFlightAborted int      `json:"in_flight_aborted"`
}

// Session 是一个逻辑会话：持有连接 + cwd/env + 执行序列。
type Session struct {
	mu sync.Mutex

	id         string
	spec       Spec
	state      State
	generation int
	transport  sshx.Transport
	cwd        string
	env        map[string]string
	execCount  int
	createdAt  int64
	lastUsedAt int64
	lastError  string
	closedAt   int64
	reused     bool

	execMu   sync.Mutex                   // 同会话 exec 串行
	inFlight map[int64]context.CancelFunc // 本次执行的取消控制器
	nextCall int64
}

// ID 返回会话 id。
func (s *Session) ID() string { return s.id }

// Name 返回会话名称。
func (s *Session) Name() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spec.Name
}

// State 返回当前状态。
func (s *Session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Cwd 返回当前工作目录。
func (s *Session) Cwd() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cwd
}

// Env 返回会话级环境变量副本。
func (s *Session) Env() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneMap(s.env)
}

// Spec 返回会话参数副本。
func (s *Session) Spec() Spec {
	s.mu.Lock()
	defer s.mu.Unlock()
	spec := s.spec
	spec.Env = cloneMap(s.env)
	return spec
}

// touch 更新最后使用时间。
func (s *Session) touch() {
	s.mu.Lock()
	s.lastUsedAt = time.Now().UnixMilli()
	s.mu.Unlock()
}

// Touch 导出最后一次使用时间，供 tools 层在每次 exec 后刷新空闲计时。
func (s *Session) Touch() { s.touch() }

// MarkBusy 把会话置为执行中，并刷新最后使用时间。
//
// ready → busy 是唯一允许的迁移目标；dead/closed/closing 状态保持不变，
// 调用方需自行处理这些状态。exec 期间 busy 会话不被 reaper 回收。
func (s *Session) MarkBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch s.state {
	case StateReady, StateBusy:
		s.state = StateBusy
		s.lastUsedAt = time.Now().UnixMilli()
		return true
	default:
		return false
	}
}

// MarkIdle 把会话从 busy 退回 ready，并刷新最后使用时间。
func (s *Session) MarkIdle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state == StateBusy {
		s.state = StateReady
		s.lastUsedAt = time.Now().UnixMilli()
		return true
	}
	return false
}

// ExecMutex 返回会话的执行互斥量。
// 同会话的 exec 必须串行，保证执行序列、cwd 状态与输出缓冲互不干扰。
func (s *Session) ExecMutex() *sync.Mutex { return &s.execMu }

// Transport 返回会话的传输层实例。
func (s *Session) Transport() sshx.Transport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transport
}

// SetCwd 更新会话当前工作目录。
func (s *Session) SetCwd(cwd string) {
	s.mu.Lock()
	s.cwd = cwd
	s.mu.Unlock()
}

// IncrementExecCount 累加执行计数。
func (s *Session) IncrementExecCount() {
	s.mu.Lock()
	s.execCount++
	s.mu.Unlock()
}

// setState 迁移状态。
func (s *Session) setState(st State) {
	s.mu.Lock()
	s.state = st
	s.mu.Unlock()
}

// Describe 返回会话事实快照。
func (s *Session) Describe() Info {
	s.mu.Lock()
	defer s.mu.Unlock()

	keys := make([]string, 0, len(s.env))
	for k := range s.env {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	info := Info{
		Session:    s.id,
		Name:       s.spec.Name,
		State:      s.state,
		Generation: s.generation,
		Cwd:        s.cwd,
		EnvKeys:    keys,
		ExecCount:  s.execCount,
		CreatedAt:  s.createdAt,
		LastUsedAt: s.lastUsedAt,
		LastError:  s.lastError,
		Reused:     s.reused,
	}
	if s.transport != nil {
		td := s.transport.Describe()
		info.Transport = td.Transport
		info.Target = td.Target
		info.MasterAlive = td.MasterAlive
	}
	if info.LastUsedAt > 0 {
		info.IdleS = (time.Now().UnixMilli() - info.LastUsedAt) / 1000
	}
	return info
}

// acquireExec 登记一次执行，返回调用 id 与取消函数。
func (s *Session) AcquireExec(ctx context.Context) (int64, context.Context, context.CancelFunc) {
	s.mu.Lock()
	s.nextCall++
	id := s.nextCall
	s.mu.Unlock()

	child, cancel := context.WithCancel(ctx)

	s.mu.Lock()
	if s.inFlight == nil {
		s.inFlight = map[int64]context.CancelFunc{}
	}
	s.inFlight[id] = cancel
	s.mu.Unlock()

	return id, child, cancel
}

// releaseExec 注销一次执行。
func (s *Session) ReleaseExec(id int64) {
	s.mu.Lock()
	delete(s.inFlight, id)
	s.mu.Unlock()
}

// abortInFlight 中止全部在途执行，返回被中止的调用数。
func (s *Session) abortInFlight() int {
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.inFlight))
	for _, c := range s.inFlight {
		cancels = append(cancels, c)
	}
	s.inFlight = map[int64]context.CancelFunc{}
	s.mu.Unlock()

	for _, c := range cancels {
		c()
	}
	return len(cancels)
}

// TransportFactory 构造一个传输层实例。
//
// 默认使用 sshx.CreateTransport；注入点存在的意义是让 session 层的
// 状态机、复用、回收逻辑可以在不触碰真实网络的前提下被单测覆盖。
type TransportFactory func(namespace string, cfg *config.Config) sshx.Transport

// Store 是会话仓库：active + history + singleflight。
type Store struct {
	mu      sync.RWMutex
	active  map[string]*Session
	history []*Session
	pending map[string]*singleflightCall
	cfg     *config.Config
	kh      *sshx.KnownHostStore

	// transportFactory 允许测试注入假传输层；nil 时使用默认实现。
	transportFactory TransportFactory

	reaperStop chan struct{}
	reaperDone chan struct{}
	reaperOnce sync.Once
}

// singleflightCall 是同 key 的合并单元。
type singleflightCall struct {
	done   chan struct{}
	result *AcquireResult
	err    error
}

// AcquireResult 描述一次 start 的结果事实。
type AcquireResult struct {
	Session *Session
	Created bool
	Reused  bool
	Rebuilt bool // 断线重建：沿用 id/name/cwd/env，只换物理连接
}

// CloseOptions 控制关闭行为。
type CloseOptions struct {
	Force  bool
	Reason string
}

// NewStore 构造会话仓库。
func NewStore(cfg *config.Config, kh *sshx.KnownHostStore) *Store {
	return &Store{
		active:  map[string]*Session{},
		pending: map[string]*singleflightCall{},
		cfg:     cfg,
		kh:      kh,
	}
}

// SetTransportFactory 注入自定义传输层工厂。仅供测试使用。
//
// 必须在任何会话创建之前调用；已存在的会话不受影响。
func (s *Store) SetTransportFactory(f TransportFactory) {
	s.mu.Lock()
	s.transportFactory = f
	s.mu.Unlock()
}

// newTransport 按当前工厂构造传输层。
func (s *Store) newTransport(namespace string) sshx.Transport {
	s.mu.RLock()
	f := s.transportFactory
	s.mu.RUnlock()

	if f != nil {
		return f(namespace, s.cfg)
	}
	return sshx.CreateTransport(namespace, s.cfg)
}

// NewID 生成一个会话 id：ssh-<12hex>。
func (s *Store) NewID() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败时退化为时间派生，保证 ID 唯一性不被完全破坏。
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (8 * i))
		}
	}
	return "ssh-" + hex.EncodeToString(b)
}

// ValidateName 校验并归一化会话名。
func (s *Store) ValidateName(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if !nameRE.MatchString(name) {
		return "", mcperrors.New(mcperrors.CodeInvalidArg,
			fmt.Sprintf("会话名 %q 不合法", name),
			"会话名须以字母或数字开头，只能包含字母、数字、下划线、点、短横线，最长 64 字符")
	}
	return name, nil
}

// Resolve 按 id 或 name 查找会话（含 tombstone）。
//
// active 的 map key 是 session id，因此按名称查找必须遍历，
// 否则 dead 会话（尚未进 history）无法按名字命中，同名重建会失效。
//
// 锁顺序：Store.mu → Session.mu，与 Reap / List 保持一致。
func (s *Store) Resolve(ref string) *Session {
	if ref == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	if sess, ok := s.active[ref]; ok {
		return sess
	}
	for _, sess := range s.active {
		if sess.Name() == ref {
			return sess
		}
	}
	for _, sess := range s.history {
		if sess.ID() == ref || sess.Name() == ref {
			return sess
		}
	}
	return nil
}

// List 返回会话快照列表。includeClosed 为 true 时包含 tombstone。
func (s *Store) List(includeClosed bool) []Info {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []Info
	for _, sess := range s.active {
		out = append(out, sess.Describe())
	}
	if includeClosed {
		for _, sess := range s.history {
			out = append(out, sess.Describe())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Session < out[j].Session })
	return out
}

// Count 返回活动会话数。
func (s *Store) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.active)
}

// CanStart 判断是否可以新建会话。
func (s *Store) CanStart() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.active) < s.cfg.MaxSessions
}

// AcquireOrCreate 创建或复用会话。
//
// 同名并发调用会被合并为一次物理连接（singleflight）。
func (s *Store) AcquireOrCreate(ctx context.Context, spec Spec, onExists string) (*AcquireResult, error) {
	if onExists == "" {
		onExists = "reuse"
	}
	switch onExists {
	case "reuse", "error", "replace":
	default:
		return nil, mcperrors.New(mcperrors.CodeInvalidArg,
			fmt.Sprintf("on_exists=%q 非法", onExists),
			"on_exists 只能取 reuse / error / replace")
	}

	key := spec.Name
	if key == "" {
		key = fmt.Sprintf("%s@%s:%d", spec.User, spec.Host, spec.Port)
	}

	s.mu.Lock()
	if call, ok := s.pending[key]; ok {
		s.mu.Unlock()
		<-call.done
		return call.result, call.err
	}
	call := &singleflightCall{done: make(chan struct{})}
	s.pending[key] = call
	s.mu.Unlock()

	result, err := s.doAcquire(ctx, spec, onExists)

	s.mu.Lock()
	call.result, call.err = result, err
	delete(s.pending, key)
	s.mu.Unlock()
	close(call.done)

	return result, err
}

// doAcquire 是 AcquireOrCreate 的实际执行体。
func (s *Store) doAcquire(ctx context.Context, spec Spec, onExists string) (*AcquireResult, error) {
	found := s.Resolve(spec.Name)

	if found != nil {
		st := found.State()

		// 复用前必须校验连接存活，绝不把死连接当活连接返回。
		tr := found.Transport()
		if (st == StateReady || st == StateBusy) && tr != nil && !tr.IsAlive() {
			s.markDead(found, "connection lost")
			st = StateDead
		}

		switch st {
		case StateReady, StateBusy:
			switch onExists {
			case "error":
				return nil, mcperrors.New(mcperrors.CodeSessionExists,
					fmt.Sprintf("会话 %q 已存在", found.Spec().Name),
					"改用 on_exists=reuse 复用，或 on_exists=replace 重建，或换一个 name")
			case "replace":
				if _, err := s.Close(ctx, found.ID(), CloseOptions{Force: true, Reason: "replaced"}); err != nil {
					return nil, err
				}
				found = nil
			default:
				found.touch()
				found.mu.Lock()
				found.reused = true
				found.mu.Unlock()
				return &AcquireResult{Session: found, Reused: true}, nil
			}
		case StateDead, StateClosed:
			// 断线重建：保留 id/name/cwd/env/execCount，只换物理连接。
			return s.rebuild(ctx, found)
		case StateStarting:
			// starting 只在连接建立过程中存在（此时同 key 被 singleflight 合并）。
			// 若仍走到这里说明上一轮建立失败后残留，按 dead 处理并重建。
			s.markDead(found, "previous connect did not complete")
			return s.rebuild(ctx, found)
		}
	}

	if !s.CanStart() {
		return nil, mcperrors.New(mcperrors.CodeSessionLimit,
			fmt.Sprintf("活动会话数已达上限 %d", s.cfg.MaxSessions),
			"用 ssh_close {all:true} 关闭部分会话，或调大 SSH_MCP_MAX_SESSIONS")
	}

	sess, err := s.newSession(spec)
	if err != nil {
		return nil, err
	}

	if err := sess.transport.Connect(ctx, spec.ConnectSpec()); err != nil {
		_ = sess.transport.Close()
		return nil, wrapConnectError(err, spec)
	}

	// 连接建立成功：starting → ready。
	sess.setState(StateReady)

	s.mu.Lock()
	s.active[sess.id] = sess
	s.mu.Unlock()

	return &AcquireResult{Session: sess, Created: true}, nil
}

// rebuild 对 dead/closed 会话重建物理连接。
func (s *Store) rebuild(ctx context.Context, old *Session) (*AcquireResult, error) {
	old.mu.Lock()
	spec := old.spec
	spec.Env = cloneMap(old.env)
	cwd := old.cwd
	old.mu.Unlock()

	tr := s.newTransport(old.id)
	if err := tr.Connect(ctx, spec.ConnectSpec()); err != nil {
		_ = tr.Close()
		old.mu.Lock()
		old.state = StateDead
		old.lastError = err.Error()
		old.mu.Unlock()
		return nil, wrapConnectError(err, spec)
	}

	old.mu.Lock()
	// 重建期间可能已被并发关闭：此时不得把会话重新拉回 active。
	// 必须在改写 state 之前捕获，否则 closed 恒为 false，会话会被"复活"。
	closed := old.state == StateClosed || old.state == StateClosing
	old.transport = tr
	old.generation++
	old.state = StateReady
	old.lastError = ""
	old.cwd = cwd
	old.mu.Unlock()

	tr.OnDisconnect(func(reason string) { s.onDisconnect(old, reason) })

	// 重建后重新入 active；期间已被关闭的会话不再复活。
	if !closed {
		s.mu.Lock()
		s.active[old.id] = old
		s.mu.Unlock()
	}

	old.touch()
	return &AcquireResult{Session: old, Reused: true, Rebuilt: true}, nil
}

// newSession 构造一个未连接的新会话。
func (s *Store) newSession(spec Spec) (*Session, error) {
	if spec.Name == "" {
		spec.Name = s.NewID()
	} else {
		name, err := s.ValidateName(spec.Name)
		if err != nil {
			return nil, err
		}
		spec.Name = name
	}
	if spec.Env == nil {
		spec.Env = map[string]string{}
	}

	now := time.Now().UnixMilli()
	sess := &Session{
		id:         s.NewID(),
		spec:       spec,
		state:      StateStarting,
		cwd:        spec.Cwd,
		env:        cloneMap(spec.Env),
		createdAt:  now,
		lastUsedAt: now,
		inFlight:   map[int64]context.CancelFunc{},
	}
	// namespace 与 SessionID 一一对应，是多会话隔离的锚点。
	sess.transport = s.newTransport(sess.id)
	sess.transport.OnDisconnect(func(reason string) { s.onDisconnect(sess, reason) })
	return sess, nil
}

// onDisconnect 处理传输层断线回调。
func (s *Store) onDisconnect(sess *Session, reason string) {
	sess.mu.Lock()
	if sess.state == StateClosing || sess.state == StateClosed {
		sess.mu.Unlock()
		return
	}
	sess.state = StateDead
	sess.lastError = reason
	sess.mu.Unlock()

	// 中止全部在途执行。
	sess.abortInFlight()
}

// markDead 把会话标记为 dead。
func (s *Store) markDead(sess *Session, reason string) {
	sess.mu.Lock()
	sess.state = StateDead
	sess.lastError = reason
	sess.mu.Unlock()
	sess.abortInFlight()
}

// Close 关闭一个会话。
func (s *Store) Close(ctx context.Context, ref string, opts CloseOptions) (*CloseReport, error) {
	sess := s.Resolve(ref)
	if sess == nil {
		return nil, mcperrors.New(mcperrors.CodeSessionNotFound,
			fmt.Sprintf("会话 %q 不存在", ref),
			"用 ssh_list 查看现存会话")
	}

	id := sess.ID()
	name := sess.Name()

	report := &CloseReport{
		Session:  id,
		Name:     name,
		State:    StateClosed,
		Reason:   opts.Reason,
		Released: []string{},
	}

	// 先摘除，避免 reaper 与 exec 再命中。
	s.mu.Lock()
	delete(s.active, id)
	s.mu.Unlock()

	sess.setState(StateClosing)

	aborted := sess.abortInFlight()
	report.InFlightAborted = aborted

	if tr := sess.Transport(); tr != nil {
		_ = tr.Close()
	}

	sess.mu.Lock()
	sess.state = StateClosed
	sess.closedAt = time.Now().UnixMilli()
	sess.mu.Unlock()

	s.pushHistory(sess)
	return report, nil
}

// CloseAll 关闭全部活动会话。
func (s *Store) CloseAll(ctx context.Context) error {
	s.mu.RLock()
	refs := make([]string, 0, len(s.active))
	for _, sess := range s.active {
		refs = append(refs, sess.ID())
	}
	s.mu.RUnlock()

	for _, ref := range refs {
		if _, err := s.Close(ctx, ref, CloseOptions{Force: true, Reason: "close_all"}); err != nil {
			return err
		}
	}
	return nil
}

// pushHistory 把会话压入历史环形队列。
func (s *Store) pushHistory(sess *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history = append(s.history, sess)
	if max := s.cfg.HistorySize; max > 0 && len(s.history) > max {
		s.history = s.history[len(s.history)-max:]
	}
}

// reapCandidate 描述一个待回收会话及其回收原因。
type reapCandidate struct {
	sess   *Session
	reason string
}

// Reap 回收空闲超限或超龄的会话，返回回收数量。
func (s *Store) Reap(ctx context.Context) error {
	now := time.Now()
	ttl := s.cfg.SessionTTL
	maxLife := s.cfg.MaxLifetime

	s.mu.RLock()
	var candidates []reapCandidate
	for _, sess := range s.active {
		sess.mu.Lock()
		st := sess.state
		lastUsed := sess.lastUsedAt
		created := sess.createdAt
		sess.mu.Unlock()

		// busy / closing / closed 会话不回收。
		if st == StateBusy || st == StateClosing || st == StateClosed {
			continue
		}

		// 连接已断开：立即回收，不等空闲 TTL。
		if tr := sess.Transport(); tr != nil && !tr.IsAlive() {
			candidates = append(candidates, reapCandidate{sess: sess, reason: "connection_lost"})
			continue
		}

		idle := now.Sub(time.UnixMilli(lastUsed))
		age := now.Sub(time.UnixMilli(created))

		// 绝对寿命优先于空闲判定，便于区分回收原因。
		if maxLife > 0 && age > maxLife {
			candidates = append(candidates, reapCandidate{sess: sess, reason: "max_lifetime"})
			continue
		}
		if ttl > 0 && idle > ttl {
			candidates = append(candidates, reapCandidate{sess: sess, reason: "idle_timeout"})
		}
	}
	s.mu.RUnlock()

	for _, c := range candidates {
		_, err := s.Close(ctx, c.sess.ID(), CloseOptions{Force: true, Reason: c.reason})
		if err != nil {
			return err
		}
	}
	return nil
}

// StartReaper 启动空闲回收协程。
func (s *Store) StartReaper(ctx context.Context) {
	interval := s.cfg.ReaperInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}

	s.mu.Lock()
	if s.reaperStop != nil {
		s.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	s.reaperStop = stop
	s.reaperDone = done
	s.mu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				_ = s.Reap(context.Background())
			}
		}
	}()
}

// Shutdown 停止 reaper 并关闭全部会话。
func (s *Store) Shutdown(ctx context.Context) error {
	s.reaperOnce.Do(func() {
		s.mu.Lock()
		stop := s.reaperStop
		done := s.reaperDone
		s.reaperStop = nil
		s.reaperDone = nil
		s.mu.Unlock()

		if stop != nil {
			close(stop)
		}
		if done != nil {
			<-done
		}
	})
	return s.CloseAll(ctx)
}

// cloneMap 复制 map，防止外部修改内部状态。
func cloneMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// contains 是 strings.Contains 的薄封装。
func contains(s, sub string) bool { return strings.Contains(s, sub) }

// wrapConnectError 把传输层错误包装成带码的业务错误。
func wrapConnectError(err error, spec Spec) error {
	var e *mcperrors.Error
	if mcperrors.As(err, &e) {
		return e
	}
	msg := err.Error()

	// 传输层用 "CODE: 描述" 的形式表达已知失败，直接转成对应业务码。
	switch {
	case contains(msg, "INVALID_ARG"):
		return mcperrors.New(mcperrors.CodeInvalidArg, msg, "检查参数取值").WithDetail(msg)
	case contains(msg, "AUTH_FAILED"):
		return mcperrors.New(mcperrors.CodeAuthFailed,
			fmt.Sprintf("连接 %s 认证失败", spec.Host),
			"跑 ssh_install 构建免密登录；确认 identity_file 指向那把私钥").WithDetail(msg)
	case contains(msg, "HOST_KEY_REJECTED"):
		return mcperrors.New(mcperrors.CodeHostKeyRejected,
			fmt.Sprintf("主机 %s 的密钥校验失败", spec.Host),
			"人工确认指纹后删除 known_hosts 对应行；本工具不会自动覆盖").WithDetail(msg)
	case contains(msg, "HOST_KEY_UNSUPPORTED"):
		return mcperrors.New(mcperrors.CodeHostKeyUnsupported,
			fmt.Sprintf("主机 %s 不在 known_hosts 中", spec.Host),
			"改用 strict_host_key=accept-new，或人工写入 known_hosts").WithDetail(msg)
	case contains(msg, "CONNECT_TIMEOUT"):
		return mcperrors.New(mcperrors.CodeConnectTimeout,
			fmt.Sprintf("连接 %s 超时", spec.Host),
			"检查 host/port 与防火墙规则").WithDetail(msg)
	case contains(msg, "DNS_FAILURE"):
		return mcperrors.New(mcperrors.CodeDNSFailure,
			fmt.Sprintf("解析 %s 失败", spec.Host),
			"检查主机名拼写，或直接用 IP").WithDetail(msg)
	case contains(msg, "CONNECTION_REFUSED"):
		return mcperrors.New(mcperrors.CodeConnectionRefused,
			fmt.Sprintf("连接 %s 被拒绝", spec.Host),
			"确认目标机 sshd 正在运行且端口正确").WithDetail(msg)
	default:
		return mcperrors.New(mcperrors.CodeInternal, "建立连接失败", "查看服务端 stderr 日志获取细节").WithDetail(msg)
	}
}
