package cli

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// tokenBytes 是生成 token 时的随机字节数。
//
// 32 字节 = 256 bit 熵，base64url 编码后 43 个字符。
// 足够长以抵抗离线暴力猜测，又短到能塞进 Authorization 头。
const tokenBytes = 32

// DefaultTokenPath 返回 token 的默认存放路径：~/.config/ssh-mcp/token。
//
// token 是 MCP HTTP 接入的唯一凭据，必须落在用户私有目录，
// 且文件权限收紧到 0600。
func DefaultTokenPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "ssh-mcp", "token")
}

// GenerateToken 生成一个新的随机 token 字符串。
//
// 使用 crypto/rand + base64url（无 padding），字符集为 [A-Za-z0-9_-]，
// 可直接放进 HTTP Authorization 头与 URL 查询参数。
func GenerateToken() (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成随机 token 失败: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// WriteToken 把 token 写入指定路径，权限 0600，父目录 0700。
//
// 写文件前先删掉旧文件再创建，避免旧文件残留更宽的权限位。
func WriteToken(path, token string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("token 路径为空")
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("token 内容为空")
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建目录 %s 失败: %w", dir, err)
	}

	// 先删旧的：已存在文件的权限不会被 chmod 之外的逻辑重置，
	// 删掉重建可以确保权限位严格是 0600。
	_ = os.Remove(path)

	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("写入 token 文件 %s 失败: %w", path, err)
	}
	// 显式再 chmod 一次，防止 umask / 已存在文件带来的意外。
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("设置 token 文件权限失败: %w", err)
	}
	return nil
}

// ReadToken 读取指定路径的 token。
//
// 文件不存在时返回空字符串与 nil —— 调用方据此判断「尚未生成」。
func ReadToken(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("读取 token 文件 %s 失败: %w", path, err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// EnsureToken 保证 token 文件存在，存在则原样返回，不存在则生成并落盘。
//
// 这是 serve 启动时的默认行为：首次运行自动生成，后续运行复用，
// 保证客户端不必重新配置。
func EnsureToken(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return GenerateToken()
	}
	tok, err := ReadToken(path)
	if err != nil {
		return "", err
	}
	if tok != "" {
		return tok, nil
	}
	tok, err = GenerateToken()
	if err != nil {
		return "", err
	}
	if err := WriteToken(path, tok); err != nil {
		return "", err
	}
	return tok, nil
}

// RotateToken 强制生成新 token 并覆盖写入，返回新 token。
func RotateToken(path string) (string, error) {
	tok, err := GenerateToken()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(path) == "" {
		return tok, nil
	}
	if err := WriteToken(path, tok); err != nil {
		return "", err
	}
	return tok, nil
}

// TokenMatches 恒定时间比较两个 token。
//
// 用 crypto/subtle 避免通过响应时间侧信道逐字节猜测。
func TokenMatches(got, want string) bool {
	g := strings.TrimSpace(got)
	w := strings.TrimSpace(want)
	if g == "" || w == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(g), []byte(w)) == 1
}
