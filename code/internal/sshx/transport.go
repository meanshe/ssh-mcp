// Package sshx 实现基于 golang.org/x/crypto/ssh 的物理连接层。
//
// 依赖方向约束：本包不 import internal/session。连接参数与执行结果类型
// 一律定义在本包，session 层单向依赖本包。
package sshx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/meanshe/ssh-mcp/internal/config"
)

// ConnectSpec 描述一次 SSH 连接的参数。
type ConnectSpec struct {
	Host           string
	Port           int
	User           string
	IdentityFile   string
	ConnectTimeout time.Duration
	StrictHostKey  string // accept-new | strict | off
	LegacyCompat   bool

	// HostKeyAlias 是主机密钥校验时使用的别名。
	// 对应 ssh_config 的 HostKeyAlias：多个别名指向同一台机器时，
	// 用它让 known_hosts 里只留一条记录。空则用 host:port。
	HostKeyAlias string
}

// ExecOptions 是一次执行的本地策略。
type ExecOptions struct {
	Timeout        time.Duration
	MaxOutputBytes int
	EnforceTimeout bool
}

// ExecResult 是单次命令执行的事实结果。
type ExecResult struct {
	RC         int
	Stdout     string
	Stderr     string
	OK         bool // RC == 0 && !TimedOut
	TimedOut   bool
	Truncated  bool
	DurationMs int64
}

// Transport 是一次物理 SSH 连接的抽象，与会话语义解耦。
type Transport interface {
	Namespace() string
	Connect(ctx context.Context, spec ConnectSpec) error
	Exec(ctx context.Context, command string, opts ExecOptions) (ExecResult, error)
	IsAlive() bool
	Describe() TransportInfo
	Close() error
	OnDisconnect(cb func(reason string))
}

// TransportInfo 是传输层的事实快照。
type TransportInfo struct {
	Transport   string `json:"transport"`
	Target      string `json:"target"`
	MasterAlive bool   `json:"master_alive"`
	LastError   string `json:"last_error"`
}

// TransportName 是本实现的能力标识。
const TransportName = "x/crypto-ssh"

// XcryptoTransport 是 Transport 的 x/crypto 实现。
// 每个会话持有独立实例，内部持有一个 *ssh.Client。
type XcryptoTransport struct {
	mu sync.Mutex

	namespace string
	cfg       *config.Config

	client    *ssh.Client
	connected bool
	closed    bool
	dead      bool // watch() 已观测到断线
	lastError string
	target    string

	onDisconnect func(reason string)
	disconnectCh chan struct{}
	closeOnce    sync.Once
}

// CreateTransport 构造传输实例；namespace 与 SessionID 一一对应。
func CreateTransport(namespace string, cfg *config.Config) Transport {
	return &XcryptoTransport{
		namespace:    namespace,
		cfg:          cfg,
		disconnectCh: make(chan struct{}),
	}
}

// Namespace 返回会话 id，用作隔离锚点。
func (t *XcryptoTransport) Namespace() string { return t.namespace }

// OnDisconnect 注册断线回调。连接建立后触发一次。
func (t *XcryptoTransport) OnDisconnect(cb func(reason string)) {
	t.mu.Lock()
	t.onDisconnect = cb
	t.mu.Unlock()
}

// IsAlive 返回连接是否仍然可用。
//
// 判定完全基于 watch() 维护的状态位，绝不调用 client.Wait()：
// Wait() 会阻塞到连接关闭，在活连接上就是永久挂起。
func (t *XcryptoTransport) IsAlive() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.connected && !t.closed && !t.dead && t.client != nil
}

// Describe 返回传输层事实快照。
func (t *XcryptoTransport) Describe() TransportInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return TransportInfo{
		Transport:   TransportName,
		Target:      t.target,
		MasterAlive: t.connected && !t.closed && !t.dead && t.client != nil,
		LastError:   t.lastError,
	}
}

// Connect 建立 SSH 连接。
//
// 只走密钥认证（等价 BatchMode=yes），不注册 password / keyboard-interactive，
// 因此不会在无 TTY 的场景下卡在交互提示上。
func (t *XcryptoTransport) Connect(ctx context.Context, spec ConnectSpec) error {
	t.mu.Lock()
	if t.connected {
		t.mu.Unlock()
		return nil
	}
	t.mu.Unlock()

	if spec.Host == "" {
		return fmt.Errorf("INVALID_ARG: host 不能为空")
	}
	if spec.Port <= 0 || spec.Port > 65535 {
		return fmt.Errorf("INVALID_ARG: port %d 越界", spec.Port)
	}
	if spec.User == "" {
		return fmt.Errorf("INVALID_ARG: user 不能为空")
	}

	timeout := spec.ConnectTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}

	signer, err := loadSigner(spec.IdentityFile)
	if err != nil {
		return err
	}

	policy := spec.StrictHostKey
	if policy == "" {
		policy = t.cfg.StrictHostKey
	}

	cfg := &ssh.ClientConfig{
		User: spec.User,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		// HostKeyCallback 在 Connect 时按策略装配，见 hostKeyCallback。
		HostKeyCallback: t.hostKeyCallback(policy, spec.HostKeyAlias),
		Timeout:         timeout,
	}

	if spec.LegacyCompat || t.cfg.LegacyCompat {
		ApplyLegacyCompat(cfg, true)
	}

	addr := net.JoinHostPort(spec.Host, fmt.Sprintf("%d", spec.Port))

	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return classifyDialError(err, spec.Host, spec.Port)
	}

	// 用 ctx 控制握手超时：x/crypto 的 ssh.Dial 不接受 ctx，
	// 因此先 Dial 再用 conn 的 deadline 兜底。
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}

	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = conn.Close()
		return classifyHandshakeError(err)
	}
	// 握手完成后清除 deadline，后续由 keepalive 负责保活。
	_ = conn.SetDeadline(time.Time{})

	client := ssh.NewClient(sshConn, chans, reqs)

	t.mu.Lock()
	t.client = client
	t.connected = true
	t.dead = false
	t.target = fmt.Sprintf("%s@%s:%d", spec.User, spec.Host, spec.Port)
	t.mu.Unlock()

	// 常驻 goroutine 等待连接断开，等价于 ssh2 的 close 事件。
	go t.watch(client)

	t.startKeepalive()
	return nil
}

// hostKeyCallback 按策略返回 host key 校验回调。
//
// alias 非空时用它代替 host:port 作为 known_hosts 的记录键，
// 对应 ssh_config 的 HostKeyAlias 语义。
func (t *XcryptoTransport) hostKeyCallback(policy, alias string) ssh.HostKeyCallback {
	if policy == StrictOff {
		return ssh.InsecureIgnoreHostKey()
	}
	store, err := NewKnownHostStore(t.cfg.KnownHostsFile, policy)
	if err != nil {
		// 无法打开 known_hosts 时退化为不校验会导致安全降级，
		// 因此返回一个总是失败的回调，把错误显式暴露给调用方。
		return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			return fmt.Errorf("HOST_KEY_UNSUPPORTED: 打开 known_hosts 失败: %v", err)
		}
	}
	return store.Callback(alias)
}

// watch 阻塞等待连接断开，触发断线回调。
func (t *XcryptoTransport) watch(client *ssh.Client) {
	err := client.Wait()

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.connected = false
	t.dead = true
	reason := "connection closed by peer"
	if err != nil {
		reason = err.Error()
	}
	t.lastError = reason
	cb := t.onDisconnect
	t.mu.Unlock()

	t.closeOnce.Do(func() { close(t.disconnectCh) })
	if cb != nil {
		cb(reason)
	}
}

// startKeepalive 定时发送 keepalive 请求，探测对端存活。
func (t *XcryptoTransport) startKeepalive() {
	interval := t.cfg.KeepaliveInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	t.mu.Lock()
	client := t.client
	t.mu.Unlock()
	if client == nil {
		return
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-t.disconnectCh:
				return
			case <-ticker.C:
				_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
				if err != nil {
					// 发送失败说明连接已不可用，交给 watch 收尾。
					return
				}
			}
		}
	}()
}

// Exec 在远端执行命令。
//
// 每次调用新建独立 channel；stdout/stderr 读入本次调用局部缓冲，
// 互不干扰。超时只关闭本地 channel，远端进程可能仍在运行。
func (t *XcryptoTransport) Exec(ctx context.Context, command string, opts ExecOptions) (ExecResult, error) {
	t.mu.Lock()
	client := t.client
	connected := t.connected
	closed := t.closed
	t.mu.Unlock()

	if closed {
		return ExecResult{}, fmt.Errorf("TRANSPORT_LOST: 连接已关闭")
	}
	if !connected || client == nil {
		return ExecResult{}, fmt.Errorf("TRANSPORT_LOST: 连接不可用")
	}

	sess, err := client.NewSession()
	if err != nil {
		t.setLastError(err)
		return ExecResult{}, fmt.Errorf("TRANSPORT_LOST: 创建会话失败: %w", err)
	}
	defer sess.Close()

	stdoutPipe, err := sess.StdoutPipe()
	if err != nil {
		return ExecResult{}, fmt.Errorf("打开 stdout 失败: %w", err)
	}
	stderrPipe, err := sess.StderrPipe()
	if err != nil {
		return ExecResult{}, fmt.Errorf("打开 stderr 失败: %w", err)
	}

	if err := sess.Start(command); err != nil {
		t.setLastError(err)
		return ExecResult{}, fmt.Errorf("启动命令失败: %w", err)
	}

	start := time.Now()

	// 超时控制：到点后关闭 channel，让 Wait 返回。
	timeout := opts.Timeout
	var timer *time.Timer
	var timeoutCh <-chan time.Time
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		defer timer.Stop()
		timeoutCh = timer.C
	}

	maxBytes := opts.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = t.cfg.MaxOutputBytes
	}

	var (
		stdoutBuf boundedBuffer
		stderrBuf boundedBuffer
		timedOut  bool
		wg        sync.WaitGroup
	)

	// 并发读取 stdout / stderr，避免管道写满造成死锁。
	// 读端错误在 channel 被关闭时属正常现象，不中断执行。
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = stdoutBuf.readAll(stdoutPipe, maxBytes)
	}()
	go func() {
		defer wg.Done()
		_ = stderrBuf.readAll(stderrPipe, maxBytes)
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- sess.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-timeoutCh:
		timedOut = true
		// 关闭 channel 会让 Wait 返回。
		_ = sess.Close()
		waitErr = <-waitCh
	}

	wg.Wait()

	result := ExecResult{
		Stdout:     stdoutBuf.String(),
		Stderr:     stderrBuf.String(),
		TimedOut:   timedOut,
		Truncated:  stdoutBuf.truncated || stderrBuf.truncated,
		DurationMs: time.Since(start).Milliseconds(),
	}

	if timedOut {
		result.RC = 124
		result.Stderr += fmt.Sprintf("\nssh-mcp: command timed out after %s", timeout)
		result.OK = false
		return result, nil
	}

	if waitErr != nil {
		var exitErr *ssh.ExitError
		if errors.As(waitErr, &exitErr) {
			result.RC = exitErr.ExitStatus()
		} else {
			t.setLastError(waitErr)
			result.RC = 255
			result.OK = false
			return result, fmt.Errorf("等待命令结束失败: %w", waitErr)
		}
	} else {
		result.RC = 0
	}

	result.OK = result.RC == 0
	return result, nil
}

// setLastError 记录最近一次传输层错误。
func (t *XcryptoTransport) setLastError(err error) {
	if err == nil {
		return
	}
	t.mu.Lock()
	t.lastError = err.Error()
	t.mu.Unlock()
}

// Close 关闭连接。幂等。
func (t *XcryptoTransport) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	client := t.client
	t.connected = false
	t.mu.Unlock()

	t.closeOnce.Do(func() { close(t.disconnectCh) })

	if client != nil {
		return client.Close()
	}
	return nil
}

// loadSigner 读取私钥并构造 signer。
func loadSigner(path string) (ssh.Signer, error) {
	if path == "" {
		return nil, fmt.Errorf("INVALID_ARG: 未指定私钥路径")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("AUTH_FAILED: 读取私钥 %s 失败: %w", path, err)
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		// 私钥带口令时给出明确提示，而不是笼统的解析失败。
		if _, ok := err.(*ssh.PassphraseMissingError); ok {
			return nil, fmt.Errorf("AUTH_FAILED: 私钥 %s 需要口令，请改用无口令密钥", path)
		}
		return nil, fmt.Errorf("AUTH_FAILED: 解析私钥 %s 失败: %w", path, err)
	}
	return signer, nil
}

// classifyDialError 把网络层错误映射为可辨识的错误码。
func classifyDialError(err error, host string, port int) error {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return fmt.Errorf("DNS_FAILURE: 解析 %s 失败: %w", host, err)
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		if opErr.Timeout() {
			return fmt.Errorf("CONNECT_TIMEOUT: 连接 %s:%d 超时", host, port)
		}
		return fmt.Errorf("CONNECTION_REFUSED: 连接 %s:%d 失败: %w", host, port, err)
	}
	return fmt.Errorf("CONNECTION_REFUSED: 连接 %s:%d 失败: %w", host, port, err)
}

// classifyHandshakeError 把握手阶段错误映射为可辨识的错误码。
func classifyHandshakeError(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unable to authenticate"), strings.Contains(msg, "no supported methods"):
		return fmt.Errorf("AUTH_FAILED: 认证失败: %w", err)
	case strings.Contains(msg, "knownhosts"), strings.Contains(msg, "host key"):
		return fmt.Errorf("HOST_KEY_REJECTED: 主机密钥校验失败: %w", err)
	default:
		return fmt.Errorf("CONNECTION_REFUSED: SSH 握手失败: %w", err)
	}
}

// boundedBuffer 是带上限的字节缓冲。
// 超过上限后停止追加但不关闭底层流，避免远端收到 SIGPIPE。
type boundedBuffer struct {
	buf       strings.Builder
	limit     int
	written   int
	truncated bool
}

// readAll 读取流内容直到 EOF 或达到上限。
func (b *boundedBuffer) readAll(r io.Reader, limit int) error {
	b.limit = limit
	tmp := make([]byte, 32*1024)
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			remain := limit - b.written
			if remain > 0 {
				if n <= remain {
					b.buf.Write(tmp[:n])
					b.written += n
				} else {
					b.buf.Write(tmp[:remain])
					b.written += remain
					b.truncated = true
				}
			} else {
				b.truncated = true
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			// 读端在 channel 被关闭时可能返回非 EOF 错误，
			// 此时已读到的内容仍然有效，不作为致命错误。
			return nil
		}
	}
}

// String 返回缓冲内容。
func (b *boundedBuffer) String() string { return b.buf.String() }
