package mcp

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/session"
	"github.com/meanshe/ssh-mcp/internal/sshx"
	"github.com/meanshe/ssh-mcp/internal/tools"
)

// ---------------------------------------------------------------------------
// 测试脚手架
// ---------------------------------------------------------------------------

func newRuntime(t *testing.T) *tools.Runtime {
	t.Helper()

	cfg := &config.Config{
		DefaultUser:    "tester",
		DefaultPort:    22,
		IdentityFile:   t.TempDir() + "/id_ed25519",
		KnownHostsFile: t.TempDir() + "/known_hosts",
		SessionTTL:     30 * 60 * 1e9,
		MaxLifetime:    4 * 60 * 60 * 1e9,
		MaxSessions:    8,
		HistorySize:    20,
		StrictHostKey:  sshx.StrictOff,
	}
	kh, err := sshx.NewKnownHostStore(cfg.KnownHostsFile, cfg.StrictHostKey)
	if err != nil {
		t.Fatalf("创建 known_hosts 失败: %v", err)
	}
	return &tools.Runtime{Config: cfg, Store: session.NewStore(cfg, kh), KnownHosts: kh}
}

func connect(t *testing.T, rt *tools.Runtime) *sdk.ClientSession {
	t.Helper()

	srv, err := New(rt)
	if err != nil {
		t.Fatalf("装配 Server 失败: %v", err)
	}

	st, ct := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatalf("服务端 Connect 失败: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	cli := sdk.NewClient(&sdk.Implementation{Name: "t", Version: "0"}, nil)
	cs, err := cli.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatalf("客户端 Connect 失败: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// schemaOf 把工具的 InputSchema 序列化为 map。
func schemaOf(t *testing.T, tool *sdk.Tool) map[string]any {
	t.Helper()

	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatalf("序列化 schema 失败: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("反序列化 schema 失败: %v", err)
	}
	return m
}

// ---------------------------------------------------------------------------
// 注册完整性
// ---------------------------------------------------------------------------

func TestNewRegistersExactlySeventeenTools(t *testing.T) {
	cs := connect(t, newRuntime(t))

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}
	if len(list.Tools) != 17 {
		t.Fatalf("工具数应为 17，实际 %d", len(list.Tools))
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
		if _, ok := want[tool.Name]; !ok {
			t.Errorf("出现未预期工具 %s", tool.Name)
			continue
		}
		want[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("工具 %s 缺少描述", tool.Name)
		}
	}
	for name, ok := range want {
		if !ok {
			t.Errorf("工具 %s 未注册", name)
		}
	}
}

// ---------------------------------------------------------------------------
// Schema 推断：required / omitempty
// ---------------------------------------------------------------------------

func TestInputSchemaRequiredOnlyForNonOmitEmptyFields(t *testing.T) {
	cs := connect(t, newRuntime(t))

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}

	for _, tool := range list.Tools {
		schema := schemaOf(t, tool)
		props, _ := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]any)

		reqSet := map[string]bool{}
		for _, r := range required {
			s, _ := r.(string)
			reqSet[s] = true
		}

		switch tool.Name {
		case "ssh_start":
			// host 无 omitempty → required。
			if !reqSet["host"] {
				t.Error("ssh_start.host 应为 required")
			}
			// 其余字段都有 omitempty → 不 required。
			for _, opt := range []string{"user", "port", "name", "identity_file", "cwd", "env"} {
				if reqSet[opt] {
					t.Errorf("ssh_start.%s 带 omitempty，不应出现在 required", opt)
				}
				if _, ok := props[opt]; !ok {
					t.Errorf("ssh_start.%s 应出现在 properties", opt)
				}
			}
		case "ssh_exec":
			// session / command 无 omitempty → required。
			for _, r := range []string{"session", "command"} {
				if !reqSet[r] {
					t.Errorf("ssh_exec.%s 应为 required", r)
				}
			}
			if reqSet["timeout_s"] {
				t.Error("ssh_exec.timeout_s 带 omitempty，不应出现在 required")
			}
		case "ssh_install":
			if !reqSet["host"] {
				t.Error("ssh_install.host 应为 required")
			}
			// password 是废弃字段，必须显式声明，否则 additionalProperties:false 会拒掉整个调用。
			if _, ok := props["password"]; !ok {
				t.Error("ssh_install.password 应显式出现在 properties 中")
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Schema 推断：*bool 联合类型
// ---------------------------------------------------------------------------

func TestInputSchemaBoolPointerIsNullableUnion(t *testing.T) {
	cs := connect(t, newRuntime(t))

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}

	for _, tool := range list.Tools {
		if tool.Name != "ssh_exec" {
			continue
		}
		schema := schemaOf(t, tool)
		props, _ := schema["properties"].(map[string]any)
		persist, _ := props["persist_cwd"].(map[string]any)
		if persist == nil {
			t.Fatal("ssh_exec.persist_cwd 应出现在 properties")
		}

		typ, ok := persist["type"].([]any)
		if !ok {
			t.Fatalf("persist_cwd.type 应为联合类型，实际 %#v", persist["type"])
		}
		got := map[string]bool{}
		for _, tv := range typ {
			s, _ := tv.(string)
			got[s] = true
		}
		if !got["null"] || !got["boolean"] {
			t.Errorf("persist_cwd 应为 [null, boolean]，实际 %#v", typ)
		}
	}
}

// ---------------------------------------------------------------------------
// Schema 推断：additionalProperties=false
// ---------------------------------------------------------------------------

func TestInputSchemaDisallowsAdditionalProperties(t *testing.T) {
	cs := connect(t, newRuntime(t))

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}

	for _, tool := range list.Tools {
		schema := schemaOf(t, tool)
		ap, ok := schema["additionalProperties"].(bool)
		if !ok || ap {
			t.Errorf("工具 %s 的 inputSchema 应带 additionalProperties=false，实际 %#v",
				tool.Name, schema["additionalProperties"])
		}
	}
}

// ---------------------------------------------------------------------------
// Schema 推断：字段描述来自 jsonschema tag
// ---------------------------------------------------------------------------

func TestInputSchemaFieldDescriptions(t *testing.T) {
	cs := connect(t, newRuntime(t))

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}

	for _, tool := range list.Tools {
		if tool.Name != "ssh_exec" {
			continue
		}
		schema := schemaOf(t, tool)
		props, _ := schema["properties"].(map[string]any)
		cmd, _ := props["command"].(map[string]any)
		desc, _ := cmd["description"].(string)
		if desc == "" {
			t.Errorf("ssh_exec.command 应有描述，实际 %#v", cmd)
		}
	}
}

// ---------------------------------------------------------------------------
// 输出 Schema 生成
// ---------------------------------------------------------------------------

func TestOutputSchemaIsGenerated(t *testing.T) {
	cs := connect(t, newRuntime(t))

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}

	for _, tool := range list.Tools {
		if tool.OutputSchema == nil {
			t.Errorf("工具 %s 应生成 outputSchema", tool.Name)
		}
	}
}

func TestOutputSchemaContainsExpectedFields(t *testing.T) {
	cs := connect(t, newRuntime(t))

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}

	for _, tool := range list.Tools {
		if tool.Name != "ssh_list" {
			continue
		}
		raw, err := json.Marshal(tool.OutputSchema)
		if err != nil {
			t.Fatalf("序列化 outputSchema 失败: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("反序列化 outputSchema 失败: %v", err)
		}
		props, _ := m["properties"].(map[string]any)
		for _, field := range []string{"ok", "sessions", "total", "active", "max_sessions"} {
			if _, ok := props[field]; !ok {
				t.Errorf("ssh_list outputSchema 缺少字段 %s，实际 %#v", field, props)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// StructuredContent 与错误双通道
// ---------------------------------------------------------------------------

func TestSuccessPathPopulatesStructuredContent(t *testing.T) {
	cs := connect(t, newRuntime(t))

	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "ssh_list",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("调用失败: %v", err)
	}
	if res.IsError {
		t.Fatalf("ssh_list 不应报错: %s", textOf(res))
	}
	if res.StructuredContent == nil {
		t.Fatal("成功结果应含 structuredContent")
	}

	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	if m["ok"] != true {
		t.Errorf("ok 应为 true，实际 %v", m["ok"])
	}
	if _, ok := m["total"]; !ok {
		t.Errorf("total 字段缺失: %#v", m)
	}

	// Content 为空时 SDK 应补一个 JSON 文本块。
	if textOf(res) == "" {
		t.Error("成功结果应含文本内容")
	}
}

func TestErrorPathIsIsErrorWithCode(t *testing.T) {
	cs := connect(t, newRuntime(t))

	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "ssh_exec",
		Arguments: map[string]any{"session": "", "command": "echo"},
	})
	if err != nil {
		t.Fatalf("调用本身不应失败（应是工具级错误）: %v", err)
	}
	if !res.IsError {
		t.Fatal("非法参数应返回 IsError=true")
	}

	text := textOf(res)
	if text == "" {
		t.Fatal("错误结果应含文本内容")
	}
	if !has(text, "INVALID_ARG") {
		t.Errorf("错误文本应含 INVALID_ARG，实际: %s", text)
	}
}

// ---------------------------------------------------------------------------
// 未声明字段在进 handler 前被拒绝
// ---------------------------------------------------------------------------

func TestUnknownFieldIsRejected(t *testing.T) {
	cs := connect(t, newRuntime(t))

	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "ssh_list",
		Arguments: map[string]any{"not_a_real_field": 1},
	})
	if err == nil && res != nil && !res.IsError {
		t.Fatal("未声明字段应被拒绝")
	}
}

// ---------------------------------------------------------------------------
// contracts 与 schema 的一致性
// ---------------------------------------------------------------------------

// 契约里声明的字段名必须与 JSON tag 一致，
// 否则 schema 推断出的字段名会与调用方预期不符。
//
// 注意：不能用「序列化 struct 再看键」的方式断言 —— 带 omitempty 的字段
// 在零值时会被省略。这里直接读反射元数据。
func TestContractsJSONTagsMatchFieldNames(t *testing.T) {
	cases := []struct {
		v      any
		fields map[string]string
	}{
		{contracts.StartInput{}, map[string]string{
			"Host": "host", "User": "user", "Port": "port", "Name": "name",
			"IdentityFile": "identity_file", "Cwd": "cwd", "Env": "env",
			"ConnectTimeoutS": "connect_timeout_s", "IdleTTLS": "idle_ttl_s",
			"OnExists": "on_exists", "StrictHostKey": "strict_host_key",
			"LegacyCompat": "legacy_compat",
		}},
		{contracts.ExecInput{}, map[string]string{
			"Session": "session", "Command": "command", "Cwd": "cwd", "Env": "env",
			"TimeoutS": "timeout_s", "MaxOutputBytes": "max_output_bytes",
			"EnforceTimeout": "enforce_timeout", "Root": "root",
			"PersistCwd": "persist_cwd",
		}},
		{contracts.CloseInput{}, map[string]string{
			"Session": "session", "All": "all", "Force": "force",
		}},
		{contracts.ListInput{}, map[string]string{
			"IncludeClosed": "include_closed", "Limit": "limit",
		}},
		{contracts.InstallInput{}, map[string]string{
			"Host": "host", "User": "user", "Port": "port", "KeyPath": "key_path",
			"KeyType": "key_type", "Force": "force", "VerifyOnly": "verify_only",
			"Password": "password",
		}},
	}

	for _, c := range cases {
		typ := reflect.TypeOf(c.v)
		for field, jsonName := range c.fields {
			f, ok := typ.FieldByName(field)
			if !ok {
				t.Errorf("%T 缺少字段 %s", c.v, field)
				continue
			}
			tag := f.Tag.Get("json")
			got := strings.Split(tag, ",")[0]
			if got != jsonName {
				t.Errorf("%T.%s 的 json tag 应为 %q，实际 %q", c.v, field, jsonName, got)
			}
		}
	}
}

// 契约的每个字段都必须带 json tag —— 缺 tag 会让字段名变成 Go 原名，
// 与调用方约定不符。
func TestContractsAllFieldsHaveJSONTag(t *testing.T) {
	inputs := []any{
		contracts.StartInput{}, contracts.ExecInput{}, contracts.CloseInput{},
		contracts.ListInput{}, contracts.InstallInput{},
	}

	for _, v := range inputs {
		typ := reflect.TypeOf(v)
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if f.Tag.Get("json") == "" {
				t.Errorf("%T.%s 缺少 json tag", v, f.Name)
			}
			if f.Tag.Get("jsonschema") == "" {
				t.Errorf("%T.%s 缺少 jsonschema 描述", v, f.Name)
			}
		}
	}
}

// 带 omitempty 的字段在 schema 中必须是可选的；
// 不带 omitempty 的字段必须进入 required。
//
// 这里用反射算出期望的 required 集合，与 SDK 实际推断出的 schema 交叉核对，
// 避免"测试写死一份期望值"与实现脱节。
func TestContractsOmitEmptyDrivesRequired(t *testing.T) {
	cs := connect(t, newRuntime(t))

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list 失败: %v", err)
	}

	inputs := map[string]any{
		"ssh_start":   contracts.StartInput{},
		"ssh_exec":    contracts.ExecInput{},
		"ssh_close":   contracts.CloseInput{},
		"ssh_list":    contracts.ListInput{},
		"ssh_install": contracts.InstallInput{},
	}

	for _, tool := range list.Tools {
		v, ok := inputs[tool.Name]
		if !ok {
			continue
		}

		// 反射算出期望的 required 集合。
		want := map[string]bool{}
		typ := reflect.TypeOf(v)
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			parts := strings.Split(f.Tag.Get("json"), ",")
			if parts[0] == "" {
				t.Errorf("%T.%s 的 json tag 缺少字段名", v, f.Name)
				continue
			}
			hasOmit := false
			for _, opt := range parts[1:] {
				if opt == "omitempty" {
					hasOmit = true
				}
			}
			if !hasOmit {
				want[parts[0]] = true
			}
		}

		// schema 里实际的 required 集合。
		schema := schemaOf(t, tool)
		required, _ := schema["required"].([]any)
		got := map[string]bool{}
		for _, r := range required {
			s, _ := r.(string)
			got[s] = true
		}

		for name := range want {
			if !got[name] {
				t.Errorf("工具 %s：字段 %s 无 omitempty，应出现在 required", tool.Name, name)
			}
		}
		for name := range got {
			if !want[name] {
				t.Errorf("工具 %s：字段 %s 带 omitempty，不应出现在 required", tool.Name, name)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// 辅助
// ---------------------------------------------------------------------------

func textOf(res *sdk.CallToolResult) string {
	out := ""
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			out += tc.Text
		}
	}
	return out
}

func has(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
