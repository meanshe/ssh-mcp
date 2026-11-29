package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------------------------------------------------------------------------
// version
// ---------------------------------------------------------------------------

func TestVersionCommand(t *testing.T) {
	root := NewRootCommand()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"version"})

	if err := root.Execute(); err != nil {
		t.Fatalf("version 命令失败: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, Current().Version) {
		t.Errorf("version 输出未包含版本号 %q: %s", Current().Version, got)
	}
	if !strings.Contains(got, "commit:") || !strings.Contains(got, "platform:") {
		t.Errorf("version 输出缺少 commit/platform 字段: %s", got)
	}
}

func TestVersionCommandShort(t *testing.T) {
	root := NewRootCommand()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"version", "--short"})

	if err := root.Execute(); err != nil {
		t.Fatalf("version --short 失败: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != Current().Version {
		t.Errorf("version --short 应只输出版本号，实际 %q", got)
	}
}

// ---------------------------------------------------------------------------
// token
// ---------------------------------------------------------------------------

func TestGenerateToken(t *testing.T) {
	tok, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken 失败: %v", err)
	}
	if len(tok) != 43 {
		t.Errorf("token 长度应为 43（32 字节 base64url），实际 %d: %q", len(tok), tok)
	}
	// base64url 字符集，不含 + / = 等 URL 不安全字符。
	for _, c := range tok {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_", c) {
			t.Errorf("token 含非法字符 %q: %q", c, tok)
			break
		}
	}
	// 两次生成必须不同。
	tok2, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken 失败: %v", err)
	}
	if tok == tok2 {
		t.Error("两次生成的 token 不应相同")
	}
}

func TestWriteReadToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "token")

	tok, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken 失败: %v", err)
	}
	if err := WriteToken(path, tok); err != nil {
		t.Fatalf("WriteToken 失败: %v", err)
	}

	got, err := ReadToken(path)
	if err != nil {
		t.Fatalf("ReadToken 失败: %v", err)
	}
	if got != tok {
		t.Errorf("读回的 token 与写入不一致: %q != %q", got, tok)
	}

	// 文件不存在时返回空串 + nil，不算错误。
	missing, err := ReadToken(filepath.Join(dir, "nope"))
	if err != nil {
		t.Errorf("读取不存在的 token 文件不应报错: %v", err)
	}
	if missing != "" {
		t.Errorf("不存在的 token 文件应返回空串，实际 %q", missing)
	}
}

func TestEnsureTokenIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")

	first, err := EnsureToken(path)
	if err != nil {
		t.Fatalf("EnsureToken 首次失败: %v", err)
	}
	second, err := EnsureToken(path)
	if err != nil {
		t.Fatalf("EnsureToken 二次失败: %v", err)
	}
	if first != second {
		t.Errorf("EnsureToken 应复用已有 token: %q != %q", first, second)
	}

	rotated, err := RotateToken(path)
	if err != nil {
		t.Fatalf("RotateToken 失败: %v", err)
	}
	if rotated == first {
		t.Error("RotateToken 应生成新 token")
	}
	after, err := ReadToken(path)
	if err != nil {
		t.Fatalf("ReadToken 失败: %v", err)
	}
	if after != rotated {
		t.Errorf("轮换后文件内容应等于新 token: %q != %q", after, rotated)
	}
}

func TestTokenMatches(t *testing.T) {
	tok := "abc123"
	if !TokenMatches(tok, "abc123") {
		t.Error("相同 token 应匹配")
	}
	if TokenMatches(tok, "abc124") {
		t.Error("不同 token 不应匹配")
	}
	if TokenMatches("", tok) {
		t.Error("空 token 不应匹配")
	}
	if TokenMatches(tok, "") {
		t.Error("空期望值不应匹配")
	}
	// 前后空白应被忽略（HTTP 头解析常带空格）。
	if !TokenMatches("  abc123  ", "abc123") {
		t.Error("前后空白应被忽略")
	}
}

func TestTokenCommandOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")

	root := NewRootCommand()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"token", "--path", path})

	if err := root.Execute(); err != nil {
		t.Fatalf("token 命令失败: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "token:") || !strings.Contains(got, path) {
		t.Errorf("token 命令输出不符合预期: %s", got)
	}

	// --show 必须打印出可用的 token。
	root2 := NewRootCommand()
	var out2 strings.Builder
	root2.SetOut(&out2)
	root2.SetErr(&out2)
	root2.SetArgs([]string{"token", "--path", path, "--show"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("token --show 失败: %v", err)
	}
	tok, err := ReadToken(path)
	if err != nil {
		t.Fatalf("ReadToken 失败: %v", err)
	}
	if strings.TrimSpace(out2.String()) != tok {
		t.Errorf("token --show 输出与文件内容不一致: %q != %q", out2.String(), tok)
	}
}

// TestResolveTokenPathPriority 验证 token 文件路径的四级优先级：
// --path > 进程环境变量 > 配置文件 > 默认路径。
func TestResolveTokenPathPriority(t *testing.T) {
	dir := t.TempDir()
	fromFlag := filepath.Join(dir, "flag")
	fromEnv := filepath.Join(dir, "env")
	fromFile := filepath.Join(dir, "file")

	// 配置文件里放一个 SSH_MCP_TOKEN_FILE。
	// 注意：直接写原始路径，不要用 %q —— 那会把 Windows 路径的反斜杠转义成双写。
	cfgPath := filepath.Join(dir, "config.env")
	cfgBody := "SSH_MCP_TOKEN_FILE=" + fromFile + "\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatalf("写配置文件失败: %v", err)
	}

	// 1) --path 最高优先。
	t.Setenv("SSH_MCP_TOKEN_FILE", fromEnv)
	if got := resolveTokenPath(fromFlag, cfgPath); got != fromFlag {
		t.Errorf("--path 优先级失效，得到 %q", got)
	}

	// 2) 环境变量次之，压过配置文件。
	if got := resolveTokenPath("", cfgPath); got != fromEnv {
		t.Errorf("环境变量优先级失效，得到 %q", got)
	}

	// 3) 配置文件高于默认值。
	os.Unsetenv("SSH_MCP_TOKEN_FILE")
	if got := resolveTokenPath("", cfgPath); got != fromFile {
		t.Errorf("配置文件优先级失效，得到 %q", got)
	}

	// 4) 都没有时用默认路径。
	if got := resolveTokenPath("", filepath.Join(dir, "missing.env")); got != DefaultTokenPath() {
		t.Errorf("默认路径失效，得到 %q", got)
	}
}

// ---------------------------------------------------------------------------
// serve --http：真实 HTTP + token 鉴权 + 真实 MCP 协议
// ---------------------------------------------------------------------------
func TestServeHTTPWithTokenAuth(t *testing.T) {
	if testing.Short() {
		t.Skip("需要启动真实 HTTP 服务")
	}

	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	token, err := EnsureToken(tokenPath)
	if err != nil {
		t.Fatalf("EnsureToken 失败: %v", err)
	}

	addr := freeAddr(t)

	rt, srv, cleanup, err := assemble(globalFlags{})
	if err != nil {
		t.Fatalf("assemble 失败: %v", err)
	}
	defer cleanup()
	_ = rt

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		_ = runHTTP(ctx, srv, serveOptions{
			http:           true,
			addr:           addr,
			tokenPath:      tokenPath,
			sessionTimeout: 0,
		})
	}()

	// 等待端口就绪。
	waitForPort(t, addr)

	base := "http://" + addr

	// --- 1. 无 token 必须 401 ---
	resp, err := http.Post(base+"/", "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`))
	if err != nil {
		t.Fatalf("无 token 请求失败: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("无 token 应返回 401，实际 %d", resp.StatusCode)
	}

	// --- 2. 错误 token 必须 401 ---
	req, _ := http.NewRequest(http.MethodPost, base+"/", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`))
	req.Header.Set("Authorization", "Bearer wrong-token-value")
	req.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("错误 token 请求失败: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("错误 token 应返回 401，实际 %d", resp2.StatusCode)
	}

	// --- 3. 正确 token 必须能完成 MCP 握手并列出工具 ---
	session, err := sdk.NewClient(&sdk.Implementation{
		Name:    "http-test-client",
		Version: "0.0.1",
	}, nil).Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: base,
		HTTPClient: &http.Client{
			Transport: &authTransport{token: token},
		},
	}, nil)
	if err != nil {
		t.Fatalf("带 token 的 MCP 握手失败: %v", err)
	}
	defer session.Close()

	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}
	if len(list.Tools) != 17 {
		t.Errorf("工具总数应为 17，实际 %d", len(list.Tools))
	}

	// --- 4. 工具调用必须能走通 ---
	res, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "ssh_hosts",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("ssh_hosts 调用失败: %v", err)
	}
	if res == nil {
		t.Fatal("ssh_hosts 返回 nil")
	}
}

// authTransport 给每个请求加上 Bearer token。
type authTransport struct {
	token string
	base  http.RoundTripper
}

func (t *authTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

// freeAddr 取一个空闲的本地端口。
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("获取空闲端口失败: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// waitForPort 等待端口开始监听。
func waitForPort(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("端口 %s 未在超时内就绪", addr)
}

// cobraCommandForTest 提供一个只带输出缓冲区的最小替身（保留供将来扩展使用）。
type cobraCommandForTest struct {
	out *strings.Builder
}

func (c *cobraCommandForTest) OutOrStdout() *strings.Builder { return c.out }

// ---------------------------------------------------------------------------
// daemon 模式
// ---------------------------------------------------------------------------

func TestServeDaemonRejectsWithoutHTTP(t *testing.T) {
	root := NewRootCommand()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"serve", "--daemon"})

	err := root.Execute()
	if err == nil {
		t.Fatal("--daemon 不带 --http 应报错")
	}
	if !strings.Contains(err.Error(), "--daemon") {
		t.Errorf("错误信息应说明 --daemon 依赖 --http，实际: %v", err)
	}
}

// ---------------------------------------------------------------------------
// daemon 生命周期：启动 → 鉴权访问 → stop
// ---------------------------------------------------------------------------

func TestDaemonLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("需要启动真实后台进程")
	}
	if runtime.GOOS == "windows" {
		t.Skip("daemon 依赖 setsid 脱离终端，Windows 行为不同")
	}

	dir := t.TempDir()
	binPath := filepath.Join(dir, "ssh-mcp")
	if runtime.GOOS == "windows" {
		binPath += ".exe"
	}
	buildCLI(t, binPath)

	pidFile := filepath.Join(dir, "ssh-mcp.pid")
	tokenFile := filepath.Join(dir, "token")
	addr := freeAddr(t)

	// 启动后台进程。
	cmd := exec.Command(binPath, "serve", "--http", "--daemon",
		"--addr", addr, "--pid-file", pidFile, "--token-file", tokenFile)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("启动 daemon 失败: %v", err)
	}

	// 等 pid 文件出现。
	waitForFile(t, pidFile, 15*time.Second)
	waitForPort(t, addr)

	token, err := ReadToken(tokenFile)
	if err != nil {
		t.Fatalf("ReadToken 失败: %v", err)
	}
	if token == "" {
		t.Fatal("daemon 应自动生成 token")
	}

	// pid 文件只能有 pid，不能混入日志。
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("读取 pid 文件失败: %v", err)
	}
	first, _, _ := strings.Cut(string(raw), "\n")
	if _, err := strconv.Atoi(strings.TrimSpace(first)); err != nil {
		t.Errorf("pid 文件首行不是合法 pid: %q", raw)
	}

	// 带 token 应能握手。
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session, err := sdk.NewClient(&sdk.Implementation{
		Name:    "daemon-test-client",
		Version: "0.0.1",
	}, nil).Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:   "http://" + addr,
		HTTPClient: &http.Client{Transport: &authTransport{token: token}},
	}, nil)
	if err != nil {
		t.Fatalf("daemon 握手失败: %v", err)
	}
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}
	if len(list.Tools) != 17 {
		t.Errorf("工具总数应为 17，实际 %d", len(list.Tools))
	}
	session.Close()

	// 停止后台进程。
	pid, alreadyStopped, err := stopDaemon(pidFile)
	if err != nil {
		t.Fatalf("stopDaemon 失败: %v", err)
	}
	if alreadyStopped {
		t.Fatal("进程应仍在运行，stopDaemon 不应报告 alreadyStopped")
	}
	if err := waitProcessExit(pid, 15*time.Second); err != nil {
		t.Errorf("daemon 未在超时内退出: %v", err)
	}

	// 幂等：进程已退出后再 stop 一次应当成功，并清理残留 pid 文件。
	pid2, alreadyStopped2, err := stopDaemon(pidFile)
	if err != nil {
		t.Fatalf("重复 stopDaemon 应幂等成功，实际报错: %v", err)
	}
	if !alreadyStopped2 {
		t.Error("进程已退出时应报告 alreadyStopped")
	}
	if pid2 != pid {
		t.Errorf("重复 stopDaemon 返回的 pid 不一致: %d vs %d", pid2, pid)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Errorf("进程已退出后 pid 文件应被清理，实际仍存在: %v", err)
	}
}

// buildCLI 编译 ssh-mcp 二进制到指定路径。
func buildCLI(t *testing.T, out string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", out, "../../cmd/ssh-mcp")
	cmd.Dir = "."
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("编译 ssh-mcp 失败: %v", err)
	}
}

// waitForFile 等待文件出现。
func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("文件 %s 未在超时内出现", path)
}

// ---------------------------------------------------------------------------
// pid 文件
// ---------------------------------------------------------------------------

// TestStopDaemonStalePIDFile 验证 stop 对「进程已死但 pid 文件残留」
// 的幂等语义：不应报错，且应清理残留的 pid 文件。
//
// 这是常见场景 —— daemon 被 SIGKILL / OOM 杀掉时，自身的 defer 清理
// 不会执行，pid 文件会留在磁盘上。
func TestStopDaemonStalePIDFile(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "ssh-mcp.pid")

	// 写一个几乎不可能被占用的 pid，模拟进程已死但文件残留。
	const deadPID = 0x7FFFFFF0
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(deadPID)+"\n"), 0o644); err != nil {
		t.Fatalf("写 pid 文件失败: %v", err)
	}

	pid, alreadyStopped, err := stopDaemon(pidFile)
	if err != nil {
		t.Fatalf("stopDaemon 对陈旧 pid 文件应幂等成功，实际报错: %v", err)
	}
	if !alreadyStopped {
		t.Error("进程已死时应报告 alreadyStopped")
	}
	if pid != deadPID {
		t.Errorf("返回的 pid 不一致: 期望 %d，实际 %d", deadPID, pid)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Errorf("陈旧 pid 文件应被清理，实际仍存在: %v", err)
	}
}

// TestStopDaemonMissingPIDFile 验证 pid 文件不存在时 stop 幂等成功。
func TestStopDaemonMissingPIDFile(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "ssh-mcp.pid")

	pid, alreadyStopped, err := stopDaemon(pidFile)
	if err != nil {
		t.Fatalf("pid 文件不存在时应幂等成功，实际报错: %v", err)
	}
	if !alreadyStopped {
		t.Error("pid 文件不存在时应报告 alreadyStopped")
	}
	if pid != 0 {
		t.Errorf("pid 文件不存在时应返回 0，实际 %d", pid)
	}
}

// TestStopDaemonInvalidPIDFile 验证 pid 文件内容非法时报错而非静默。
func TestStopDaemonInvalidPIDFile(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "ssh-mcp.pid")

	if err := os.WriteFile(pidFile, []byte("not-a-pid\n"), 0o644); err != nil {
		t.Fatalf("写 pid 文件失败: %v", err)
	}
	if _, _, err := stopDaemon(pidFile); err == nil {
		t.Error("pid 文件内容非法时应返回错误")
	}
}

// TestProcessAliveSelf 验证进程存活探测对当前进程返回 true。
//
// 探活逻辑在不同平台实现不同（Unix 用信号 0，Windows 用 Win32 退出码），
// 这里验证两条路径都至少能正确识别「活着」。
func TestProcessAliveSelf(t *testing.T) {
	if !processAlive(os.Getpid()) {
		t.Error("当前进程应被判定为存活")
	}
}

func TestWritePIDFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "ssh-mcp.pid")

	if err := writePIDFile(path); err != nil {
		t.Fatalf("writePIDFile 失败: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 pid 文件失败: %v", err)
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(raw)), "%d", &pid); err != nil {
		t.Fatalf("pid 文件内容不是合法整数: %q", raw)
	}
	if pid != os.Getpid() {
		t.Errorf("pid 应为当前进程 %d，实际 %d", os.Getpid(), pid)
	}
}

// ---------------------------------------------------------------------------
// 结构化输出
// ---------------------------------------------------------------------------

func TestVersionInfoJSON(t *testing.T) {
	b, err := json.Marshal(Current())
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var probe map[string]any
	if err := json.Unmarshal(b, &probe); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	for _, k := range []string{"version", "commit", "build_time", "go_version", "platform"} {
		if _, ok := probe[k]; !ok {
			t.Errorf("版本信息缺少字段 %q", k)
		}
	}
}
