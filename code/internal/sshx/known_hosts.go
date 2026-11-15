package sshx

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Host key 校验策略。
const (
	// StrictAcceptNew：主机已知则严格校验，未知则记录并接受。
	StrictAcceptNew = "accept-new"
	// StrictVerify：主机必须已在 known_hosts 中，否则拒绝。
	StrictVerify = "strict"
	// StrictOff：完全不校验（仅用于隔离实验环境）。
	StrictOff = "off"
)

// KnownHostStore 管理 known_hosts 文件与校验策略。
type KnownHostStore struct {
	mu       sync.Mutex
	path     string
	policy   string
	callback ssh.HostKeyCallback
	loaded   bool
}

// NewKnownHostStore 打开或创建 known_hosts 文件。
// policy 为 accept-new / strict / off，非法值按 accept-new 处理。
func NewKnownHostStore(path, policy string) (*KnownHostStore, error) {
	switch policy {
	case StrictAcceptNew, StrictVerify, StrictOff:
	default:
		policy = StrictAcceptNew
	}
	if path == "" {
		return nil, fmt.Errorf("known_hosts 路径为空")
	}

	// off 策略完全不校验，不创建也不触碰 known_hosts 文件。
	if policy == StrictOff {
		return &KnownHostStore{path: path, policy: policy}, nil
	}

	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("创建 known_hosts 目录: %w", err)
		}
	}
	// 文件不存在时创建空的；已存在则保留内容。
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			return nil, fmt.Errorf("创建 known_hosts 文件: %w", err)
		}
	}

	// knownhosts.New 返回标准校验回调：已知主机且指纹一致则通过，
	// 未知主机返回 KeyError{Want: nil}，指纹不符返回 KeyError{Want: 非空}。
	cb, err := knownhosts.New(path)
	if err != nil {
		return nil, fmt.Errorf("加载 known_hosts %s: %w", path, err)
	}

	return &KnownHostStore{path: path, policy: policy, callback: cb}, nil
}

// Policy 返回当前策略。
func (k *KnownHostStore) Policy() string { return k.policy }

// Path 返回 known_hosts 文件路径。
func (k *KnownHostStore) Path() string { return k.path }

// Callback 返回用于 ssh.ClientConfig 的 HostKeyCallback。
//
// alias 非空时用它作为 known_hosts 的记录键，替代 host:port。
// 对应 ssh_config 的 HostKeyAlias 语义：多个别名指向同一台机器时，
// known_hosts 里只留一条记录。alias 不含端口，knownhosts 会自行规范化。
func (k *KnownHostStore) Callback(alias string) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if alias != "" {
			hostname = alias
		}
		return k.verify(hostname, remote, key)
	}
}

// verify 执行一次 host key 校验。
func (k *KnownHostStore) verify(hostname string, remote net.Addr, key ssh.PublicKey) error {
	if k.policy == StrictOff {
		return nil
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	err := k.callback(hostname, remote, key)
	if err == nil {
		return nil
	}

	// 撤销的密钥：无论策略如何都拒绝。
	var revoked *knownhosts.RevokedError
	if errors.As(err, &revoked) {
		return fmt.Errorf("HOST_KEY_REJECTED: 主机 %s 的密钥已被吊销", hostname)
	}

	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) {
		// 非 KeyError（如文件解析失败）：直接拒绝，不猜测。
		return fmt.Errorf("HOST_KEY_UNSUPPORTED: 校验主机 %s 失败: %w", hostname, err)
	}

	// Want 非空表示已知主机但指纹不符 —— 绝不自动覆盖。
	if len(keyErr.Want) > 0 {
		return fmt.Errorf("HOST_KEY_REJECTED: 主机 %s 的密钥与 known_hosts 不一致", hostname)
	}

	// Want 为空表示主机未知。
	if k.policy == StrictVerify {
		return fmt.Errorf("HOST_KEY_UNSUPPORTED: 主机 %s 不在 known_hosts 中", hostname)
	}

	// accept-new：未知主机追加到 known_hosts。
	if err := k.addLocked(hostname, key); err != nil {
		return err
	}
	// 关键：knownhosts.New 在加载时把文件读进内存，之后不会自动重载。
	// 追加条目后必须重建回调，否则内存里仍是旧内容，
	// 导致下次连接同一主机时被当成"未知主机"，
	// 更严重的是：主机密钥被篡改时也会被当成未知主机直接接受 ——
	// 校验将完全失效。
	cb, err := knownhosts.New(k.path)
	if err != nil {
		return fmt.Errorf("HOST_KEY_UNSUPPORTED: 重新加载 known_hosts 失败: %w", err)
	}
	k.callback = cb
	return nil
}

// addLocked 把新的 host key 追加到 known_hosts。
func (k *KnownHostStore) addLocked(hostname string, key ssh.PublicKey) error {
	entry := knownhosts.Line([]string{hostname}, key)
	if entry == "" {
		return fmt.Errorf("生成 known_hosts 条目失败")
	}

	// 追加而非重写，保留既有内容。
	f, err := os.OpenFile(k.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("追加 known_hosts: %w", err)
	}
	defer f.Close()

	if _, err := f.WriteString(entry + "\n"); err != nil {
		return fmt.Errorf("写入 known_hosts: %w", err)
	}
	return nil
}
