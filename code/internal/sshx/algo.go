package sshx

import (
	"golang.org/x/crypto/ssh"
)

// legacyHostKeyAlgos 是老旧 sshd（如 OpenSSH 6.4/7.2）唯一支持的宿主机密钥算法。
// x/crypto 的默认列表已包含 ssh-rsa，此处仅为可读性保留显式声明。
var legacyHostKeyAlgos = []string{
	"ssh-rsa",
	"ssh-ed25519",
	"ecdsa-sha2-nistp256",
}

// legacyKexAlgos 是老旧 sshd 支持但已被现代标准降级为 insecure 的密钥交换算法。
// diffie-hellman-group14-sha1 对应 OpenSSH 7.2 及更早版本。
var legacyKexAlgos = []string{
	"diffie-hellman-group14-sha1",
	"diffie-hellman-group14-sha256",
	"diffie-hellman-group1-sha1",
}

// legacyCiphers 是老旧 sshd 支持的对称加密算法。
// 默认列表中的 aes128-cbc 属于 insecure，需要显式加入。
var legacyCiphers = []string{
	"aes128-cbc",
	"aes192-cbc",
	"aes256-cbc",
	"3des-cbc",
}

// legacyMACs 是老旧 sshd 支持的 MAC 算法。hmac-sha1 在 OpenSSH 8.8 后被默认关闭。
var legacyMACs = []string{
	"hmac-sha1",
	"hmac-sha1-96",
}

// legacyHostKeyAlgosForSHA1 是当宿主机只提供 ssh-rsa 且私钥是 RSA 时
// 可能需要的签名算法。x/crypto 在服务端未声明 server-sig-algs 时会自动降级，
// 但显式列出可保证行为稳定。
var legacyHostKeyAlgosForSHA1 = []string{
	"rsa-sha2-256",
	"rsa-sha2-512",
	"ssh-rsa",
}

// ApplyLegacyCompat 在需要兼容老旧 sshd 时扩展算法列表。
//
// 现代 sshd（OpenSSH 8.5+）上开启此选项会启用 SHA-1 类算法，
// 因此默认关闭，由用户按目标设备显式开启（SSH_MCP_LEGACY_SSH=1）。
func ApplyLegacyCompat(cfg *ssh.ClientConfig, legacy bool) {
	if !legacy || cfg == nil {
		return
	}

	cfg.HostKeyAlgorithms = appendUnique(cfg.HostKeyAlgorithms, legacyHostKeyAlgos...)
	cfg.KeyExchanges = appendUnique(cfg.KeyExchanges, legacyKexAlgos...)
	cfg.Ciphers = appendUnique(cfg.Ciphers, legacyCiphers...)
	cfg.MACs = appendUnique(cfg.MACs, legacyMACs...)

	// ssh-rsa（SHA-1）签名需要客户端明确声明，否则 x/crypto 在服务端
	// 未提供 server-sig-algs 时可能拒绝使用。
	cfg.HostKeyAlgorithms = appendUnique(cfg.HostKeyAlgorithms, "ssh-rsa")
}

// appendUnique 把 extra 中不在 base 的项追加到 base 尾部，保持原有顺序。
func appendUnique(base []string, extra ...string) []string {
	seen := make(map[string]bool, len(base))
	for _, v := range base {
		seen[v] = true
	}
	for _, v := range extra {
		if !seen[v] {
			seen[v] = true
			base = append(base, v)
		}
	}
	return base
}
