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

	// PgidFile 是远端记录命令进程组 ID 的文件路径。
	//
	// 由上层脚本在命令启动时写入，值为新进程组的 PGID。
	// 超时或取消时传输层会读出该值，向整个进程组发 SIGHUP。
	PgidFile string

	// PidFile 是远端记录命令进程 PID 的文件路径。
	//
	// 作为 PgidFile 缺失时的降级：此时只能杀掉单个进程，无法覆盖其子进程。
	PidFile string

	// MetaFile 是远端记录进程身份元数据的文件路径。
	//
	// 内容形如 "pid=123\npgid=123\nstart=456\nboot=uuid"，
	// 其中 start 是 /proc/<pid>/stat 的进程启动时间（时钟节拍），
	// boot 是 /proc/sys/kernel/random/boot_id。
	// kill 之前传输层会读出这些字段并与远端当前状态比对，
	// 确认目标 PID 仍是当初那个进程，避免 PID 复用导致误杀无关进程。
	MetaFile string
}

// ExecResult 是单次命令执行的事实结果。
type ExecResult struct {
	RC         int
	Stdout     string
	Stderr     string
	OK         bool // RC == 0 && !TimedOut
	TimedOut   bool
	Killed     bool // 超时/取消时已向远端进程组发送 SIGHUP
	Truncated  bool
	DurationMs int64
}

// Transport 是一次物理 SSH 连接的抽象，与会话语义解耦。
type Transport interface {
	Namespace() string
	Connect(ctx context.Context, spec ConnectSpec) error
	Exec(ctx context.Context, command string, opts ExecOptions) (ExecResult, error)

	// ExecWithInput 在执行远端命令的同时把 stdin 的内容送入远端标准输入。
	//
	// 用于文件上传：远端 `cat > 文件` 从 stdin 取内容，
	// 这样内容以原始字节流传输，不受命令长度限制，也不必做 base64 转义。
	ExecWithInput(ctx context.Context, command string, stdin io.Reader, opts ExecOptions) (ExecResult, error)

	// KillRemote 尽力杀掉远端命令的进程组，返回是否成功送达信号。
	//
	// pgidFile / pidFile / metaFile 是远端记录进程组 ID、PID 与身份元数据的文件路径。
	// 供 ssh_kill 在关闭会话前终止远端残留进程使用。
	KillRemote(ctx context.Context, pgidFile, pidFile, metaFile string) bool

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
// 互不干扰。超时或取消时会关闭本地 channel，并向远端进程组发 SIGHUP，
// 尽量把远端残留进程一并收掉。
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
		canceled  bool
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
	case <-ctx.Done():
		// 上层取消（会话被关闭或调用方放弃）：同样视为超时路径，
		// 但需要把远端进程组杀掉，否则远端会残留孤儿进程。
		canceled = true
		timedOut = true
		_ = sess.Close()
		waitErr = <-waitCh
	}

	// 远端进程组清理：channel 已关，但仍需杀掉远端残留进程。
	// 必须在 sess.Close() 之后做：这样 channel 已经不再占用远端资源，
	// 新开一个 channel 执行 kill 才不会被阻塞。
	killed := false
	if timedOut {
		killed = t.killRemote(client, opts)
	}

	wg.Wait()

	result := ExecResult{
		Stdout:     stdoutBuf.String(),
		Stderr:     stderrBuf.String(),
		TimedOut:   timedOut,
		Killed:     killed,
		Truncated:  stdoutBuf.truncated || stderrBuf.truncated,
		DurationMs: time.Since(start).Milliseconds(),
	}

	if timedOut {
		result.RC = 124
		if canceled {
			result.Stderr += "\nssh-mcp: command canceled"
		} else {
			result.Stderr += fmt.Sprintf("\nssh-mcp: command timed out after %s", timeout)
		}
		if killed {
			result.Stderr += "\nssh-mcp: sent SIGHUP to remote process group"
		} else {
			result.Stderr += "\nssh-mcp: failed to signal remote process group"
		}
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

// ExecWithInput 在执行远端命令的同时把 stdin 的内容送入远端标准输入。
//
// 与 Exec 的差别只有一处：多开一条 stdin 管道并把 reader 的内容写进去。
// 文件上传靠这个特性实现 —— 远端执行 `cat > 目标路径`，
// 内容以原始字节流传输，因此不受命令长度限制，也不需要 base64 转义。
//
// stdin 为 nil 时行为与 Exec 完全一致。
func (t *XcryptoTransport) ExecWithInput(
	ctx context.Context,
	command string,
	stdin io.Reader,
	opts ExecOptions,
) (ExecResult, error) {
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

	// stdin 管道：只有传了内容才开，避免无谓的通道开销。
	var stdinPipe io.WriteCloser
	if stdin != nil {
		stdinPipe, err = sess.StdinPipe()
		if err != nil {
			return ExecResult{}, fmt.Errorf("打开 stdin 失败: %w", err)
		}
	}

	if err := sess.Start(command); err != nil {
		t.setLastError(err)
		return ExecResult{}, fmt.Errorf("启动命令失败: %w", err)
	}

	start := time.Now()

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
		canceled  bool
		wg        sync.WaitGroup
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = stdoutBuf.readAll(stdoutPipe, maxBytes)
	}()
	go func() {
		defer wg.Done()
		_ = stderrBuf.readAll(stderrPipe, maxBytes)
	}()

	// stdin 写入与读取并发进行：远端 `cat` 要边读边写，
	// 若先写完再读，管道填满会死锁。
	stdinDone := make(chan error, 1)
	if stdinPipe != nil {
		go func() {
			_, werr := io.Copy(stdinPipe, stdin)
			// 关闭 stdin 是必须的：远端 cat 读到 EOF 才会退出。
			_ = stdinPipe.Close()
			stdinDone <- werr
		}()
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- sess.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-timeoutCh:
		timedOut = true
		_ = sess.Close()
		waitErr = <-waitCh
	case <-ctx.Done():
		canceled = true
		timedOut = true
		_ = sess.Close()
		waitErr = <-waitCh
	}

	killed := false
	if timedOut {
		killed = t.killRemote(client, opts)
	}

	// stdin 写入协程必须收尾，否则会泄漏 goroutine。
	if stdinPipe != nil {
		<-stdinDone
	}
	wg.Wait()

	result := ExecResult{
		Stdout:     stdoutBuf.String(),
		Stderr:     stderrBuf.String(),
		TimedOut:   timedOut,
		Killed:     killed,
		Truncated:  stdoutBuf.truncated || stderrBuf.truncated,
		DurationMs: time.Since(start).Milliseconds(),
	}

	if timedOut {
		result.RC = 124
		if canceled {
			result.Stderr += "\nssh-mcp: command canceled"
		} else {
			result.Stderr += fmt.Sprintf("\nssh-mcp: command timed out after %s", timeout)
		}
		if killed {
			result.Stderr += "\nssh-mcp: sent SIGHUP to remote process group"
		} else {
			result.Stderr += "\nssh-mcp: failed to signal remote process group"
		}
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

// KillRemote 尽力杀掉远端命令的进程组，返回是否成功送达信号。
//
// 与 Exec 内部的超时清理共用同一套逻辑：优先向进程组发 SIGHUP，
// 拿不到进程组 ID 时降级为杀单个 PID。
func (t *XcryptoTransport) KillRemote(ctx context.Context, pgidFile, pidFile, metaFile string) bool {
	t.mu.Lock()
	client := t.client
	connected := t.connected
	closed := t.closed
	t.mu.Unlock()

	if closed || !connected || client == nil {
		return false
	}
	return t.killRemote(client, ExecOptions{
		PgidFile: pgidFile,
		PidFile:  pidFile,
		MetaFile: metaFile,
	})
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

// procIdentity 是远端进程的身份快照。
type procIdentity struct {
	pid   int
	pgid  int
	start int
	boot  string
}

// killRemote 尽力杀掉远端命令的进程组。
//
// 策略：
//  1. 读 MetaFile 拿到进程身份（pid/pgid/start/boot），并与远端 /proc 现状比对，
//     确认目标 PID 仍是当初那个进程；不匹配则拒绝 kill，避免误杀复用 PID 的无关进程。
//  2. 校验通过后优先向进程组发 SIGHUP（-PGID），覆盖全部子进程。
//  3. 拿不到进程组 ID 时降级为杀单个 PID。
//  4. 都没有时返回 false，调用方如实告知用户"远端可能仍在运行"。
//
// 这里刻意使用 SIGHUP 而非 SIGKILL：SIGHUP 是"会话结束"的语义，
// 远端程序通常会自行清理；SIGKILL 会让程序无法写出收尾日志。
func (t *XcryptoTransport) killRemote(client *ssh.Client, opts ExecOptions) bool {
	meta := t.readRemoteMeta(client, opts.MetaFile)

	pgid := meta.pgid
	if pgid <= 0 {
		pgid = t.readRemoteInt(client, opts.PgidFile)
	}
	pid := meta.pid
	if pid <= 0 {
		pid = t.readRemoteInt(client, opts.PidFile)
	}

	// 身份校验：只有当目标进程与元数据记录一致时才动手。
	if meta.start > 0 || meta.boot != "" {
		if !t.verifyProcIdentity(client, meta) {
			// 目标已经不是当初那个进程（或已退出）：拒绝误杀。
			return false
		}
	}

	if pgid > 0 {
		// kill -HUP -<pgid>：负号表示"发给整个进程组"。
		if t.runKill(client, fmt.Sprintf("kill -HUP -%d", pgid)) {
			t.cleanupRemoteFiles(client, opts)
			return true
		}
	}
	if pid > 0 {
		if t.runKill(client, fmt.Sprintf("kill -HUP %d", pid)) {
			t.cleanupRemoteFiles(client, opts)
			return true
		}
	}
	return false
}

// verifyProcIdentity 校验远端目标进程是否仍是元数据记录的那一个。
//
// 三重比对：
//   - boot_id 必须一致：机器重启后 PID 与 starttime 都可能重号；
//   - /proc/<pid>/stat 的 pgrp 必须等于记录的 pgid；
//   - /proc/<pid>/stat 的 starttime 必须等于记录的启动时间。
//
// 元数据不完整时（start==0 且 boot 为空）不做校验，直接放行，
// 以免因为元数据缺失导致进程杀不掉。
func (t *XcryptoTransport) verifyProcIdentity(client *ssh.Client, meta procIdentity) bool {
	if meta.pid <= 0 {
		return false
	}

	script := fmt.Sprintf(`if [ ! -r /proc/%d/stat ]; then echo GONE; exit 0; fi
ssh_mcp_stat=$(cat /proc/%d/stat 2>/dev/null)
ssh_mcp_rest=${ssh_mcp_stat##*") "}
set -f
set -- $ssh_mcp_rest
printf 'pgrp=%%s\nstart=%%s\n' "$3" "${20}"
set +f
printf 'boot=%%s\n' "$(cat /proc/sys/kernel/random/boot_id 2>/dev/null)"
`, meta.pid, meta.pid)

	out, err := t.runRemote(client, script)
	if err != nil {
		return false
	}

	live := parseProcIdentity(out)
	if live.pgid == 0 && live.start == 0 && live.boot == "" {
		// 进程已消失：视为"无需再杀"，但不算 kill 成功。
		return false
	}
	if meta.boot != "" && live.boot != "" && meta.boot != live.boot {
		// 机器重启过：PID 与 starttime 都不再可信，拒绝误杀。
		return false
	}
	if meta.start > 0 && live.start > 0 && meta.start != live.start {
		// PID 被复用：拒绝误杀。
		return false
	}
	if meta.pgid > 0 && live.pgid > 0 && meta.pgid != live.pgid {
		// 进程组已变：拒绝误杀。
		return false
	}
	return true
}

// cleanupRemoteFiles 清理远端的临时标记文件。
//
// 这些文件只是 kill 用的临时状态；留着会误导下一次执行
// （下次 exec 会先 rm -f 覆盖，但 ssh_kill 会读到陈旧值）。
func (t *XcryptoTransport) cleanupRemoteFiles(client *ssh.Client, opts ExecOptions) {
	var paths []string
	for _, p := range []string{opts.PgidFile, opts.PidFile, opts.MetaFile} {
		if p != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return
	}
	quoted := make([]string, 0, len(paths))
	for _, p := range paths {
		quoted = append(quoted, shellQuoteRemote(p))
	}
	_, _ = t.runRemote(client, "rm -f "+strings.Join(quoted, " ")+" 2>/dev/null")
}

// readRemoteMeta 读取远端进程身份元数据。
//
// 文件不存在或内容非法时返回零值（调用方据此降级）。
func (t *XcryptoTransport) readRemoteMeta(client *ssh.Client, path string) procIdentity {
	if path == "" {
		return procIdentity{}
	}
	out, err := t.runRemote(client, fmt.Sprintf("cat %s 2>/dev/null", shellQuoteRemote(path)))
	if err != nil {
		return procIdentity{}
	}
	return parseProcIdentity(out)
}

// parseProcIdentity 解析元数据文件的 key=value 行。
func parseProcIdentity(s string) procIdentity {
	var id procIdentity
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch strings.TrimSpace(key) {
		case "pid":
			id.pid = parseLeadingInt(val)
		case "pgid":
			id.pgid = parseLeadingInt(val)
		case "start":
			id.start = parseLeadingInt(val)
		case "boot":
			id.boot = val
		}
	}
	return id
}

// runKill 在远端执行一条 kill 命令，返回是否成功送达。
//
// 判定方式：kill 的退出码为 0 表示信号送达；非 0 表示失败
// （进程已退出、权限不足、进程组不存在）。
//
// 刻意不追加 "|| true"：那样会把所有失败吞成成功，
// 调用方就会向用户谎报"远端进程已杀掉"。
//
// 另一点：kill 走独立 channel，且丢弃该 channel 的 stderr。
// bash 在进程组被 SIGHUP 后会向 stderr 打 "Hangup" 作业通知，
// 那条通知属于本次 kill 的副产物，不能混进原命令的 stderr。
func (t *XcryptoTransport) runKill(client *ssh.Client, cmd string) bool {
	sess, err := client.NewSession()
	if err != nil {
		return false
	}
	defer sess.Close()

	// 把 stdout 与 stderr 都接到空设备：kill 的诊断信息不需要回传。
	if err := sess.Run(cmd + " >/dev/null 2>&1"); err != nil {
		return false
	}
	return true
}

// runRemote 在远端执行一条命令并返回 stdout。
func (t *XcryptoTransport) runRemote(client *ssh.Client, script string) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	out, err := sess.Output(script)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// readRemoteInt 读取远端文件里的第一个整数。
//
// 文件不存在或内容非法时返回 0（调用方据此降级）。
func (t *XcryptoTransport) readRemoteInt(client *ssh.Client, path string) int {
	if path == "" {
		return 0
	}
	// 路径由上层生成，不含用户输入，但仍然做单引号转义防止注入。
	sess, err := client.NewSession()
	if err != nil {
		return 0
	}
	defer sess.Close()
	out, err := sess.Output(fmt.Sprintf("cat %s 2>/dev/null", shellQuoteRemote(path)))
	if err != nil {
		return 0
	}
	return parseLeadingInt(string(out))
}

// parseLeadingInt 解析字符串开头的整数，失败返回 0。
func parseLeadingInt(s string) int {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	n := 0
	for _, c := range s[:end] {
		n = n*10 + int(c-'0')
		if n > 1<<30 {
			return 0
		}
	}
	return n
}

// shellQuoteRemote 把路径包成单引号形式，防止命令注入。
func shellQuoteRemote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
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
