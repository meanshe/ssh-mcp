// Package install 实现 SSH 免密登录的构建：密钥生成、公钥分发与验证。
//
// 安全红线：密码不进入任何工具参数、返回值、日志或异常；
// 私钥内容不出现在返回值中；公钥可以返回。
package install

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/sshx"
)

// KeyType 是支持的密钥类型。
const (
	KeyTypeEd25519 = "ed25519"
	KeyTypeRSA     = "rsa"
)

// Result 是免密安装的结果事实。
type Result struct {
	KeyPath           string
	PublicKey         string
	FingerprintSHA256 string
	Installed         bool
	Verified          bool
	Method            string // already | auto | manual_required
	ManualCommand     string
	NextAction        string
	Hints             []string
}

// Options 是一次安装的参数。
type Options struct {
	Host       string
	User       string
	Port       int
	KeyPath    string
	KeyType    string
	Force      bool
	VerifyOnly bool

	// BootstrapPassword 是一次性引导密码，由调用方从环境变量读出后传入。
	// 本包不会把它写进任何输出。
	BootstrapPassword string
}

// Installer 执行免密登录构建。
type Installer struct {
	cfg *config.Config
}

// New 构造 Installer。
func New(cfg *config.Config) *Installer { return &Installer{cfg: cfg} }

// Run 执行安装流程。
func (in *Installer) Run(ctx context.Context, opts Options) (*Result, error) {
	if opts.Host == "" {
		return nil, mcperrors.New(mcperrors.CodeInvalidArg,
			"host 不能为空", "传入目标主机 IP 或主机名")
	}
	if opts.VerifyOnly && opts.KeyType != "" && opts.KeyType != KeyTypeEd25519 && opts.KeyType != KeyTypeRSA {
		return nil, mcperrors.New(mcperrors.CodeInvalidArg,
			fmt.Sprintf("key_type=%q 非法", opts.KeyType),
			"key_type 只能取 ed25519 或 rsa")
	}

	keyPath := opts.KeyPath
	if keyPath == "" {
		keyPath = in.cfg.IdentityFile
	}
	keyPath = config.ExpandHome(keyPath)

	keyType := opts.KeyType
	if keyType == "" {
		keyType = in.cfg.DefaultKeyType
	}

	user := opts.User
	if user == "" {
		user = in.cfg.DefaultUser
	}
	port := opts.Port
	if port == 0 {
		port = in.cfg.DefaultPort
	}

	res := &Result{KeyPath: keyPath}

	// verify_only：不生成密钥，只用现有密钥验证。
	if opts.VerifyOnly {
		pub, fp, err := readPublicKey(keyPath)
		if err != nil {
			return nil, err
		}
		res.PublicKey = pub
		res.FingerprintSHA256 = fp

		ok, verr := in.verify(ctx, opts.Host, user, port, keyPath)
		res.Verified = ok
		res.Method = "already"
		if verr != nil {
			res.Hints = append(res.Hints, "当前密钥尚未生效，请执行 manual_command 后重试")
			res.ManualCommand = in.manualCommand(user, hostOrDefault(opts.Host, port), pub)
			res.NextAction = "在目标机执行上面的 manual_command，然后再次调用 ssh_install {verify_only:true}"
			return res, nil
		}
		return res, nil
	}

	// 生成或复用密钥对。
	pub, fp, err := in.ensureKeyPair(keyPath, keyType, opts.Force)
	if err != nil {
		return nil, err
	}
	res.PublicKey = pub
	res.FingerprintSHA256 = fp

	// 先验证：已免密则不碰远端。
	if ok, _ := in.verify(ctx, opts.Host, user, port, keyPath); ok {
		res.Installed = true
		res.Verified = true
		res.Method = "already"
		return res, nil
	}

	// 没有引导密码：给出人工执行的命令。
	if opts.BootstrapPassword == "" {
		res.Method = "manual_required"
		res.ManualCommand = in.manualCommand(user, hostOrDefault(opts.Host, port), pub)
		res.NextAction = "在目标机终端执行上面的 manual_command，然后再次调用 ssh_install {verify_only:true}"
		res.Hints = append(res.Hints,
			"或用一次性环境变量 SSH_MCP_BOOTSTRAP_PASSWORD 重启本服务，由本工具自动完成分发")
		return res, nil
	}

	// 用密码认证一次，把公钥幂等追加到 authorized_keys。
	if err := in.distribute(ctx, opts, user, port, pub); err != nil {
		return nil, err
	}
	res.Installed = true
	res.Method = "auto"

	ok, verr := in.verify(ctx, opts.Host, user, port, keyPath)
	res.Verified = ok
	if !ok {
		msg := "公钥已分发但密钥登录仍不可用"
		if verr != nil {
			msg += ": " + verr.Error()
		}
		return nil, mcperrors.New(mcperrors.CodeInstallFailed, msg,
			"确认目标机 ~/.ssh/authorized_keys 权限为 600、~/.ssh 权限为 700，并检查 sshd 是否允许公钥认证")
	}
	return res, nil
}

// ensureKeyPair 确保密钥对存在，返回 (公钥, 指纹)。
func (in *Installer) ensureKeyPair(keyPath, keyType string, force bool) (string, string, error) {
	privPath := privateKeyPath(keyPath)
	pubPath := publicKeyPath(keyPath)

	_, privErr := os.Stat(privPath)
	privExists := privErr == nil

	if privExists && !force {
		pub, fp, err := readPublicKey(keyPath)
		if err == nil {
			return pub, fp, nil
		}
		// 公钥缺失但私钥存在：从私钥重建公钥。
		if rebuilt, rfp, rerr := rebuildPublicKey(privPath); rerr == nil {
			if err := writeFile(pubPath, []byte(rebuilt+"\n"), 0o644); err != nil {
				return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
					"重建公钥文件失败", "检查目录写权限").WithDetail(err.Error())
			}
			return rebuilt, rfp, nil
		}
	}

	if privExists && force {
		// force：覆盖前先备份，避免误删唯一一份密钥。
		backup := privPath + ".bak"
		if err := copyFile(privPath, backup); err != nil {
			return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
				"备份旧私钥失败，已中止覆盖", "检查目录写权限").WithDetail(err.Error())
		}
	}

	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
			"创建密钥目录失败", "检查路径与权限").WithDetail(err.Error())
	}

	var (
		privPEM []byte
		err     error
	)
	switch keyType {
	case KeyTypeRSA:
		privPEM, err = generateRSA()
	case KeyTypeEd25519, "":
		privPEM, err = generateEd25519()
	default:
		return "", "", mcperrors.New(mcperrors.CodeInvalidArg,
			fmt.Sprintf("key_type=%q 非法", keyType),
			"key_type 只能取 ed25519 或 rsa")
	}
	if err != nil {
		return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
			"生成密钥失败", "重试；若是熵源问题，检查系统 /dev/urandom").WithDetail(err.Error())
	}

	if err := writeFile(privPath, privPEM, 0o600); err != nil {
		return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
			"写入私钥失败", "检查目录写权限").WithDetail(err.Error())
	}

	pub, fp, err := publicKeyFromPEM(privPEM)
	if err != nil {
		return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
			"从私钥提取公钥失败", "检查密钥文件完整性").WithDetail(err.Error())
	}
	if err := writeFile(pubPath, []byte(pub+"\n"), 0o644); err != nil {
		return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
			"写入公钥失败", "检查目录写权限").WithDetail(err.Error())
	}
	return pub, fp, nil
}

// generateEd25519 生成 ed25519 私钥（PEM）。
func generateEd25519() ([]byte, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	blk, err := ssh.MarshalPrivateKey(priv, "ssh-mcp")
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(blk), nil
}

// generateRSA 生成 3072 位 RSA 私钥（PEM）。
func generateRSA() ([]byte, error) {
	priv, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return nil, err
	}
	blk, err := ssh.MarshalPrivateKey(priv, "ssh-mcp")
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(blk), nil
}

// verify 用密钥连接并执行一次探测命令。
func (in *Installer) verify(ctx context.Context, host, user string, port int, keyPath string) (bool, error) {
	tr := sshx.CreateTransport("install-verify", in.cfg)
	spec := sshx.ConnectSpec{
		Host:           host,
		Port:           port,
		User:           user,
		IdentityFile:   keyPath,
		ConnectTimeout: 10 * 1e9,
		StrictHostKey:  in.cfg.StrictHostKey,
		LegacyCompat:   in.cfg.LegacyCompat,
	}
	if err := tr.Connect(ctx, spec); err != nil {
		_ = tr.Close()
		return false, err
	}
	defer tr.Close()

	res, err := tr.Exec(ctx, "printf ok", sshx.ExecOptions{
		Timeout:        10 * 1e9,
		MaxOutputBytes: 1024,
	})
	if err != nil {
		return false, err
	}
	return res.OK && strings.TrimSpace(res.Stdout) == "ok", nil
}

// distribute 用密码认证连接一次，把公钥幂等追加到 authorized_keys。
func (in *Installer) distribute(ctx context.Context, opts Options, user string, port int, pub string) error {
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.Password(opts.BootstrapPassword)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         15 * 1e9,
	}
	// 明示：此处仅用于一次性引导，密码不落盘、不进日志。
	client, err := ssh.Dial("tcp", fmt.Sprintf("%s:%d", opts.Host, port), cfg)
	if err != nil {
		return mcperrors.New(mcperrors.CodeInstallFailed,
			fmt.Sprintf("密码认证连接 %s 失败", opts.Host),
			"确认用户名、密码正确，且目标机 sshd 允许密码认证").WithDetail(sanitize(err.Error(), opts.BootstrapPassword))
	}
	defer client.Close()

	script := fmt.Sprintf(
		"mkdir -p ~/.ssh && chmod 700 ~/.ssh; "+
			"touch ~/.ssh/authorized_keys; "+
			"grep -qF %s ~/.ssh/authorized_keys || printf '%%s\\n' %s >> ~/.ssh/authorized_keys; "+
			"chmod 600 ~/.ssh/authorized_keys",
		shellQuote(pub), shellQuote(pub),
	)

	sess, err := client.NewSession()
	if err != nil {
		return mcperrors.New(mcperrors.CodeInstallFailed,
			"创建远端会话失败", "检查目标机 sshd 配置").WithDetail(sanitize(err.Error(), opts.BootstrapPassword))
	}
	defer sess.Close()

	var stderr strings.Builder
	sess.Stderr = &stderr
	if err := sess.Run(script); err != nil {
		return mcperrors.New(mcperrors.CodeInstallFailed,
			"写入 authorized_keys 失败",
			"确认目标机 ~/.ssh 权限为 700、authorized_keys 权限为 600").
			WithDetail(sanitize(stderr.String()+err.Error(), opts.BootstrapPassword))
	}
	return nil
}

// manualCommand 生成人工执行的命令（sh 版与 PowerShell 版）。
func (in *Installer) manualCommand(user, host, pub string) string {
	sh := fmt.Sprintf(
		`printf '%%s\n' %s >> ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys`,
		shellQuote(pub),
	)
	_ = user
	return fmt.Sprintf("在目标机上执行：\n%s\n\n（Windows 客户端可改用：\n%s\n）",
		sh, fmt.Sprintf(`powershell -c "Add-Content -Path $HOME\\.ssh\\authorized_keys -Value '%s'"`, pub))
}

// readPublicKey 从公钥文件读取公钥与指纹。
func readPublicKey(keyPath string) (string, string, error) {
	pubPath := publicKeyPath(keyPath)
	data, err := os.ReadFile(pubPath)
	if err != nil {
		return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
			fmt.Sprintf("读取公钥 %s 失败", pubPath),
			"确认密钥对已生成，或用 ssh_install 重新生成").WithDetail(err.Error())
	}
	pub := strings.TrimSpace(string(data))
	if pub == "" {
		return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
			"公钥文件为空", "删除该文件后重新运行 ssh_install")
	}
	fp, err := fingerprint(pub)
	if err != nil {
		return "", "", err
	}
	return pub, fp, nil
}

// rebuildPublicKey 从私钥重建公钥。
func rebuildPublicKey(privPath string) (string, string, error) {
	data, err := os.ReadFile(privPath)
	if err != nil {
		return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
			"读取私钥失败", "确认密钥文件存在").WithDetail(err.Error())
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		return "", "", mcperrors.New(mcperrors.CodeKeygenFailed,
			"解析私钥失败", "私钥可能已损坏或需要口令").WithDetail(err.Error())
	}
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	fp, err := fingerprint(pub)
	if err != nil {
		return "", "", err
	}
	return pub, fp, nil
}

// publicKeyFromPEM 从私钥 PEM 提取公钥。
func publicKeyFromPEM(privPEM []byte) (string, string, error) {
	signer, err := ssh.ParsePrivateKey(privPEM)
	if err != nil {
		return "", "", fmt.Errorf("解析生成的私钥失败: %w", err)
	}
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	fp, err := fingerprint(pub)
	if err != nil {
		return "", "", err
	}
	return pub, fp, nil
}

// fingerprint 计算公钥的 SHA256 指纹。
func fingerprint(pub string) (string, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pub))
	if err != nil {
		return "", mcperrors.New(mcperrors.CodeKeygenFailed,
			"解析公钥失败", "公钥格式异常，请重新生成").WithDetail(err.Error())
	}
	return ssh.FingerprintSHA256(key), nil
}

// privateKeyPath 返回私钥路径。
func privateKeyPath(keyPath string) string {
	if strings.HasSuffix(keyPath, ".pub") {
		return strings.TrimSuffix(keyPath, ".pub")
	}
	return keyPath
}

// publicKeyPath 返回公钥路径。
func publicKeyPath(keyPath string) string {
	return privateKeyPath(keyPath) + ".pub"
}

// shellQuote 把字符串包成单引号形式。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sanitize 从错误文本中剔除密码，防止密码随异常外泄。
func sanitize(text, password string) string {
	if password == "" {
		return text
	}
	return strings.ReplaceAll(text, password, "***")
}

// hostOrDefault 返回带端口的 host 描述。
func hostOrDefault(host string, port int) string {
	if port == 22 || port == 0 {
		return host
	}
	return fmt.Sprintf("%s:%d", host, port)
}

// writeFile 写文件并设置权限。
//
// os.WriteFile 的 perm 只在"创建新文件"时生效；文件已存在时权限保持不变。
// 私钥这类敏感文件必须显式 Chmod，否则可能残留 0644 甚至 0666。
func writeFile(path string, data []byte, perm os.FileMode) error {
	if err := os.WriteFile(path, data, perm); err != nil {
		return err
	}
	// Chmod 在 Windows 上是尽力而为；Linux 上确保权限精确生效。
	if err := os.Chmod(path, perm); err != nil && !errors.Is(err, os.ErrPermission) {
		return err
	}
	return nil
}

// copyFile 复制文件。
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return writeFile(dst, data, 0o600)
}
