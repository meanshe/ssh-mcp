// Package tests 存放跨包的集成测试与端到端验收测试。
package tests

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// MockSSHServer 是一个最小可用的 SSH 服务端，用于集成测试。
//
// 它接受任意公钥认证，回显被执行的命令，并支持：
//   - 主动断开连接（模拟网络抖动 / 板卡重启）
//   - 记录收到的命令，便于断言
type MockSSHServer struct {
	t   *testing.T
	ln  net.Listener
	cfg *ssh.ServerConfig

	mu       sync.Mutex
	commands []string
	conns    []net.Conn
	stopped  bool

	// Handler 可选：自定义命令处理。返回 (stdout, stderr, exitCode)。
	Handler func(cmd string) (string, string, int)
}

// NewMockSSHServer 启动一个 mock SSH 服务端。
// 密钥类型为 ed25519；测试专用，不可用于生产。
func NewMockSSHServer(t *testing.T) *MockSSHServer {
	t.Helper()

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成服务端密钥失败: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("构造 signer 失败: %v", err)
	}

	cfg := &ssh.ServerConfig{
		// 接受任意公钥：测试环境下免密认证总是成功。
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		},
		// 允许密码认证，供 ssh_install 路径测试。
		PasswordCallback: func(conn ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		},
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}

	s := &MockSSHServer{t: t, ln: ln, cfg: cfg}
	go s.serve()
	t.Cleanup(s.Close)
	return s
}

// Addr 返回监听地址。
func (s *MockSSHServer) Addr() string { return s.ln.Addr().String() }

// Host 返回监听 IP。
func (s *MockSSHServer) Host() string {
	host, _, _ := net.SplitHostPort(s.ln.Addr().String())
	return host
}

// Port 返回监听端口。
func (s *MockSSHServer) Port() int {
	_, portStr, _ := net.SplitHostPort(s.ln.Addr().String())
	p, _ := strconv.Atoi(portStr)
	return p
}

// Commands 返回已收到的命令列表副本。
func (s *MockSSHServer) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.commands))
	copy(out, s.commands)
	return out
}

// DisconnectAll 主动断开所有已建立的连接，模拟网络故障。
func (s *MockSSHServer) DisconnectAll() {
	s.mu.Lock()
	conns := make([]net.Conn, len(s.conns))
	copy(conns, s.conns)
	s.conns = nil
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// DisconnectOne 断开第 n 个已建立的连接，其余保持存活。
// 用于验证「单会话断线不影响其他会话」的隔离性。
func (s *MockSSHServer) DisconnectOne(n int) bool {
	s.mu.Lock()
	if n < 0 || n >= len(s.conns) {
		s.mu.Unlock()
		return false
	}
	c := s.conns[n]
	s.conns = append(s.conns[:n], s.conns[n+1:]...)
	s.mu.Unlock()
	_ = c.Close()
	return true
}

// ConnectionCount 返回当前已建立的连接数。
func (s *MockSSHServer) ConnectionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// Close 停止服务。
func (s *MockSSHServer) Close() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	conns := s.conns
	s.conns = nil
	s.mu.Unlock()

	_ = s.ln.Close()
	for _, c := range conns {
		_ = c.Close()
	}
}

// serve 接受连接并处理 SSH 会话。
func (s *MockSSHServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns = append(s.conns, conn)
		s.mu.Unlock()

		go s.handleConn(conn)
	}
}

// handleConn 处理单个 SSH 连接。
func (s *MockSSHServer) handleConn(conn net.Conn) {
	sshConn, chans, reqs, err := ssh.NewServerConn(conn, s.cfg)
	if err != nil {
		_ = conn.Close()
		return
	}
	defer sshConn.Close()

	go ssh.DiscardRequests(reqs)

	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		ch, chReqs, err := newChan.Accept()
		if err != nil {
			continue
		}
		go s.handleSession(ch, chReqs)
	}
}

// handleSession 处理单个会话通道：收集命令并回显。
func (s *MockSSHServer) handleSession(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()

	for req := range reqs {
		if req.Type != "exec" {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
			continue
		}

		// 解析 payload：4 字节长度 + 命令字符串。
		payload := req.Payload
		if len(payload) < 4 {
			_ = req.Reply(false, nil)
			continue
		}
		cmdLen := int(payload[0])<<24 | int(payload[1])<<16 | int(payload[2])<<8 | int(payload[3])
		if cmdLen < 0 || len(payload) < 4+cmdLen {
			_ = req.Reply(false, nil)
			continue
		}
		cmd := string(payload[4 : 4+cmdLen])

		s.mu.Lock()
		s.commands = append(s.commands, cmd)
		handler := s.Handler
		s.mu.Unlock()

		stdout, stderr, code := "ok\n", "", 0
		if handler != nil {
			stdout, stderr, code = handler(cmd)
		}

		_ = req.Reply(true, nil)
		if stdout != "" {
			_, _ = io.WriteString(ch, stdout)
		}
		if stderr != "" {
			_, _ = io.WriteString(ch.Stderr(), stderr)
		}
		// 退出状态。
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
		return
	}
}

// GenerateTestKeyPair 生成一对测试用 ed25519 密钥，返回 (私钥 PEM, 公钥 authorized_key 行)。
func GenerateTestKeyPair(t *testing.T) ([]byte, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "ssh-mcp-test")
	if err != nil {
		t.Fatalf("序列化私钥失败: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("构造公钥失败: %v", err)
	}
	return pemEncode(blk), string(ssh.MarshalAuthorizedKey(sshPub))
}

// GenerateRSAKeyPair 生成一对测试用 RSA 密钥。
func GenerateRSAKeyPair(t *testing.T) ([]byte, string) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成 RSA 密钥失败: %v", err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "ssh-mcp-test")
	if err != nil {
		t.Fatalf("序列化私钥失败: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("构造公钥失败: %v", err)
	}
	return pemEncode(blk), string(ssh.MarshalAuthorizedKey(sshPub))
}

// pemEncode 把 ssh.MarshalPrivateKey 的块编码成 PEM。
func pemEncode(blk *pem.Block) []byte {
	return pem.EncodeToMemory(blk)
}
