package tests

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/mcp"
	"github.com/meanshe/ssh-mcp/internal/session"
	"github.com/meanshe/ssh-mcp/internal/sshx"
	"github.com/meanshe/ssh-mcp/internal/tools"
)

// ---------------------------------------------------------------------------
// 集成测试：通过 SDK 内存传输做端到端验证
// ---------------------------------------------------------------------------

// newTestRuntime 构造一套完整的运行时依赖。
func newTestRuntime(t *testing.T, tweak func(*config.Config)) (*tools.Runtime, *session.Store) {
	t.Helper()

	dir := t.TempDir()
	cfg := &config.Config{
		DefaultUser:       "tester",
		DefaultPort:       22,
		IdentityFile:      dir + "/id_ed25519",
		KnownHostsFile:    dir + "/known_hosts",
		ConnectTimeout:    5 * time.Second,
		ExecTimeout:       10 * time.Second,
		SessionTTL:        30 * time.Minute,
		MaxLifetime:       4 * time.Hour,
		MaxSessions:       8,
		ReaperInterval:    time.Hour,
		MaxOutputBytes:    1 << 20,
		KeepaliveInterval: time.Hour,
		KeepaliveCountMax: 3,
		ReconnectAttempts: 1,
		CloseGrace:        100 * time.Millisecond,
		StrictHostKey:     sshx.StrictOff,
		HistorySize:       20,
		DefaultKeyType:    "ed25519",
	}
	if tweak != nil {
		tweak(cfg)
	}

	kh, err := sshx.NewKnownHostStore(cfg.KnownHostsFile, cfg.StrictHostKey)
	if err != nil {
		t.Fatalf("创建 known_hosts 失败: %v", err)
	}
	store := session.NewStore(cfg, kh)
	return &tools.Runtime{Config: cfg, Store: store, KnownHosts: kh}, store
}

// connectMCP 建立一个已连接的 MCP 客户端会话。
func connectMCP(t *testing.T, rt *tools.Runtime) *sdk.ClientSession {
	t.Helper()

	srv, err := mcp.New(rt)
	if err != nil {
		t.Fatalf("装配 MCP Server 失败: %v", err)
	}

	st, ct := sdk.NewInMemoryTransports()

	ss, err := srv.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatalf("服务端 Connect 失败: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	cli := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	cs, err := cli.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatalf("客户端 Connect 失败: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	return cs
}

// callTool 调用一个工具并返回原始结果。
func callTool(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()

	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("调用工具 %s 失败: %v", name, err)
	}
	return res
}

// structured 把 structuredContent 反序列化为 map。
func structured(t *testing.T, res *sdk.CallToolResult) map[string]any {
	t.Helper()

	if res.StructuredContent == nil {
		t.Fatalf("结果缺少 structuredContent")
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("序列化 structuredContent 失败: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("反序列化 structuredContent 失败: %v", err)
	}
	return m
}

// ---------------------------------------------------------------------------
// U12：框架装配 —— 5 个工具注册、schema 推断
// ---------------------------------------------------------------------------

func TestToolsListRegistersSeventeenTools(t *testing.T) {
	rt, _ := newTestRuntime(t, nil)
	cs := connectMCP(t, rt)

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}

	want := map[string]bool{
		"ssh_start": false, "ssh_exec": false, "ssh_close": false,
		"ssh_list": false, "ssh_hosts": false, "ssh_install": false,
		"ssh_kill": false, "ssh_ls": false, "ssh_cat": false,
		"ssh_write": false, "ssh_grep": false, "ssh_glob": false,
		"ssh_mkdir": false, "ssh_delete": false, "ssh_move": false,
		"ssh_sync": false, "ssh_push": false,
	}

	for _, tool := range list.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
		}
		if tool.Description == "" {
			t.Errorf("工具 %s 缺少描述", tool.Name)
		}
		if tool.InputSchema == nil {
			t.Errorf("工具 %s 缺少 inputSchema", tool.Name)
		}
	}

	for name, found := range want {
		if !found {
			t.Errorf("工具 %s 未注册", name)
		}
	}

	if len(list.Tools) != 17 {
		t.Errorf("工具总数应为 17，实际 %d", len(list.Tools))
	}
}

// 推断出的 schema 必须带 additionalProperties=false（拒绝未声明字段）。
func TestInputSchemaRejectsUnknownFields(t *testing.T) {
	rt, _ := newTestRuntime(t, nil)
	cs := connectMCP(t, rt)

	// 传一个未声明字段，应在进入 handler 前被 SDK 拦截。
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "ssh_list",
		Arguments: map[string]any{"not_a_real_field": 1},
	})
	if err == nil && res != nil && !res.IsError {
		t.Fatalf("未声明字段应被拒绝，但调用成功")
	}
}

// 错误路径必须返回 IsError=true，且文本含错误码与提示。
func TestToolErrorIsIsErrorWithCodeAndHint(t *testing.T) {
	rt, _ := newTestRuntime(t, nil)
	cs := connectMCP(t, rt)

	// session 为空 → INVALID_ARG。
	res := callTool(t, cs, "ssh_exec", map[string]any{"session": "", "command": "echo"})
	if !res.IsError {
		t.Fatalf("非法参数应返回 IsError=true")
	}

	text := contentText(t, res)
	if text == "" {
		t.Fatalf("错误结果应含文本内容")
	}
	// 错误文本必须包含可辨识的错误码。
	if !contains(text, "INVALID_ARG") {
		t.Errorf("错误文本应含错误码 INVALID_ARG，实际: %s", text)
	}
}

// contentText 提取结果中的全部文本内容。
func contentText(t *testing.T, res *sdk.CallToolResult) string {
	t.Helper()

	out := ""
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			out += tc.Text
		}
	}
	return out
}

// contains 是简单的子串判断。
func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

// ---------------------------------------------------------------------------
// 端到端：ssh_start → ssh_exec → ssh_list → ssh_close
// ---------------------------------------------------------------------------

func TestEndToEndSessionLifecycle(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	rt, _ := newTestRuntime(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})
	cs := connectMCP(t, rt)

	// ssh_start：创建会话。
	res := callTool(t, cs, "ssh_start", map[string]any{
		"name":          "e2e",
		"host":          srv.Host(),
		"port":          srv.Port(),
		"user":          "tester",
		"identity_file": keyPath,
	})
	if res.IsError {
		t.Fatalf("ssh_start 失败: %s", contentText(t, res))
	}

	out := structured(t, res)
	if out["session"] == nil || out["session"] == "" {
		t.Fatalf("ssh_start 应返回 session id，实际: %v", out)
	}
	sessionID, _ := out["session"].(string)
	if out["created"] != true {
		t.Errorf("首次创建 created 应为 true，实际 %v", out["created"])
	}

	// ssh_exec：执行命令。
	res = callTool(t, cs, "ssh_exec", map[string]any{
		"session": sessionID,
		"command": "echo hello",
	})
	if res.IsError {
		t.Fatalf("ssh_exec 失败: %s", contentText(t, res))
	}
	out = structured(t, res)
	if out["rc"] != float64(0) {
		t.Errorf("rc 应为 0，实际 %v", out["rc"])
	}

	// ssh_list：应看到该会话。
	res = callTool(t, cs, "ssh_list", map[string]any{})
	if res.IsError {
		t.Fatalf("ssh_list 失败: %s", contentText(t, res))
	}
	out = structured(t, res)
	if out["total"] != float64(1) {
		t.Errorf("活动会话数应为 1，实际 %v", out["total"])
	}

	// ssh_close：关闭。
	res = callTool(t, cs, "ssh_close", map[string]any{"session": sessionID})
	if res.IsError {
		t.Fatalf("ssh_close 失败: %s", contentText(t, res))
	}

	// 关闭后 active 应为 0，include_closed 能看到 tombstone。
	res = callTool(t, cs, "ssh_list", map[string]any{})
	out = structured(t, res)
	if out["total"] != float64(0) {
		t.Errorf("关闭后活动会话数应为 0，实际 %v", out["total"])
	}

	res = callTool(t, cs, "ssh_list", map[string]any{"include_closed": true})
	out = structured(t, res)
	if out["total"] == float64(0) {
		t.Errorf("include_closed 应能看到历史记录，实际 %v", out["total"])
	}
}

// 多会话隔离：同名不同 host 的会话互不干扰。
func TestEndToEndMultiSessionIsolation(t *testing.T) {
	srvA := NewMockSSHServer(t)
	srvB := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	rt, _ := newTestRuntime(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})
	cs := connectMCP(t, rt)

	start := func(name, host string, port int) string {
		t.Helper()
		res := callTool(t, cs, "ssh_start", map[string]any{
			"name":          name,
			"host":          host,
			"port":          port,
			"user":          "tester",
			"identity_file": keyPath,
		})
		if res.IsError {
			t.Fatalf("ssh_start %s 失败: %s", name, contentText(t, res))
		}
		id, _ := structured(t, res)["session"].(string)
		return id
	}

	idA := start("iso-a", srvA.Host(), srvA.Port())
	idB := start("iso-b", srvB.Host(), srvB.Port())

	if idA == idB {
		t.Fatalf("不同会话应有不同 id")
	}

	// A 上执行命令，B 不受影响。
	res := callTool(t, cs, "ssh_exec", map[string]any{
		"session": idA,
		"command": "echo only-a",
		"env":     map[string]any{"VAR_A": "1"},
	})
	if res.IsError {
		t.Fatalf("ssh_exec 失败: %s", contentText(t, res))
	}

	// A 的 cwd 与 env 只影响 A。
	out := structured(t, res)
	if out["cwd"] == nil {
		t.Fatalf("exec 结果应含 cwd")
	}

	// B 的会话状态仍是 ready 且未被执行影响。
	res = callTool(t, cs, "ssh_list", map[string]any{})
	out = structured(t, res)
	if out["total"] != float64(2) {
		t.Fatalf("应有 2 个活动会话，实际 %v", out["total"])
	}
}

// 断线后同名 ssh_start 应重建连接并保留 env。
func TestEndToEndRebuildAfterDisconnect(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	rt, _ := newTestRuntime(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})
	cs := connectMCP(t, rt)

	res := callTool(t, cs, "ssh_start", map[string]any{
		"name":          "rebuild",
		"host":          srv.Host(),
		"port":          srv.Port(),
		"user":          "tester",
		"identity_file": keyPath,
		"env":           map[string]any{"KEEP": "yes"},
	})
	if res.IsError {
		t.Fatalf("ssh_start 失败: %s", contentText(t, res))
	}
	firstID, _ := structured(t, res)["session"].(string)

	// 断开所有连接。
	srv.DisconnectAll()
	time.Sleep(200 * time.Millisecond)

	// 同名重建。
	res = callTool(t, cs, "ssh_start", map[string]any{
		"name":          "rebuild",
		"host":          srv.Host(),
		"port":          srv.Port(),
		"user":          "tester",
		"identity_file": keyPath,
	})
	if res.IsError {
		t.Fatalf("同名重建失败: %s", contentText(t, res))
	}
	out := structured(t, res)
	newID, _ := out["session"].(string)
	if newID != firstID {
		t.Errorf("重建应保留会话 id，实际 %s → %s", firstID, newID)
	}
	if out["rebuilt"] != true {
		t.Errorf("重建后 rebuilt 应为 true，实际 %v", out["rebuilt"])
	}
}
