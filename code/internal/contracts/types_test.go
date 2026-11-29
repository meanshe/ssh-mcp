package contracts

import (
	"reflect"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// 契约自洽性
// ---------------------------------------------------------------------------

// inputs 是全部 17 个工具的入参类型。
func inputs() []reflect.Type {
	return []reflect.Type{
		reflect.TypeOf(StartInput{}),
		reflect.TypeOf(ExecInput{}),
		reflect.TypeOf(CloseInput{}),
		reflect.TypeOf(ListInput{}),
		reflect.TypeOf(HostsInput{}),
		reflect.TypeOf(InstallInput{}),
		reflect.TypeOf(KillInput{}),
		reflect.TypeOf(LsInput{}),
		reflect.TypeOf(CatInput{}),
		reflect.TypeOf(WriteInput{}),
		reflect.TypeOf(GrepInput{}),
		reflect.TypeOf(GlobInput{}),
		reflect.TypeOf(MkdirInput{}),
		reflect.TypeOf(DeleteInput{}),
		reflect.TypeOf(MoveInput{}),
		reflect.TypeOf(SyncInput{}),
		reflect.TypeOf(PushInput{}),
	}
}

// outputs 是全部 17 个工具的出参类型。
func outputs() []reflect.Type {
	return []reflect.Type{
		reflect.TypeOf(StartOutput{}),
		reflect.TypeOf(ExecOutput{}),
		reflect.TypeOf(CloseOutput{}),
		reflect.TypeOf(ListOutput{}),
		reflect.TypeOf(HostsOutput{}),
		reflect.TypeOf(InstallOutput{}),
		reflect.TypeOf(KillOutput{}),
		reflect.TypeOf(LsOutput{}),
		reflect.TypeOf(CatOutput{}),
		reflect.TypeOf(WriteOutput{}),
		reflect.TypeOf(GrepOutput{}),
		reflect.TypeOf(GlobOutput{}),
		reflect.TypeOf(MkdirOutput{}),
		reflect.TypeOf(DeleteOutput{}),
		reflect.TypeOf(MoveOutput{}),
		reflect.TypeOf(SyncOutput{}),
		reflect.TypeOf(PushOutput{}),
	}
}

// 每个字段都必须有 json tag 和 jsonschema 描述 ——
// 缺 json tag 会让字段名变成 Go 原名，与调用方约定不符；
// 缺 jsonschema 描述会让 LLM 看不到字段含义。
func TestAllFieldsHaveTags(t *testing.T) {
	for _, typ := range append(inputs(), outputs()...) {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if f.Tag.Get("json") == "" {
				t.Errorf("%s.%s 缺少 json tag", typ.Name(), f.Name)
			}
			if f.Tag.Get("jsonschema") == "" {
				t.Errorf("%s.%s 缺少 jsonschema 描述", typ.Name(), f.Name)
			}
		}
	}
}

// json tag 的字段名必须是合法的 snake_case 标识符。
//
// 例外：timeoutMs 是功能清单明确指定的驼峰参数名（表达"毫秒"单位，
// 且与 timeout_s 旧字段形成清晰对照），按契约保留，不纳入 snake_case 约束。
func TestJSONTagNamesAreSnakeCase(t *testing.T) {
	camelCaseAllowlist := map[string]bool{
		"ExecInput.TimeoutMs": true,
	}
	for _, typ := range append(inputs(), outputs()...) {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name == "" {
				t.Errorf("%s.%s 的 json tag 缺少字段名", typ.Name(), f.Name)
				continue
			}
			if camelCaseAllowlist[typ.Name()+"."+f.Name] {
				continue
			}
			if name != strings.ToLower(name) {
				t.Errorf("%s.%s 的 json 名 %q 不是小写", typ.Name(), f.Name, name)
			}
			for _, r := range name {
				if !(r >= 'a' && r <= 'z') && r != '_' && !(r >= '0' && r <= '9') {
					t.Errorf("%s.%s 的 json 名 %q 含非法字符", typ.Name(), f.Name, name)
					break
				}
			}
		}
	}
}

// 出参必须含 ok 字段 —— 工具层用它表达成功/失败。
func TestOutputsHaveOKField(t *testing.T) {
	for _, typ := range outputs() {
		f, ok := typ.FieldByName("OK")
		if !ok {
			t.Errorf("%s 缺少 OK 字段", typ.Name())
			continue
		}
		if f.Type.Kind() != reflect.Bool {
			t.Errorf("%s.OK 应为 bool，实际 %s", typ.Name(), f.Type)
		}
	}
}

// 错误通道字段：code / message / hint 必须齐备，
// 否则 Agent 拿到的错误信息不完整。
func TestOutputsHaveErrorChannelFields(t *testing.T) {
	for _, typ := range outputs() {
		for _, name := range []string{"Code", "Message", "Hint"} {
			if _, ok := typ.FieldByName(name); !ok {
				t.Errorf("%s 缺少错误通道字段 %s", typ.Name(), name)
			}
		}
	}
}

// 错误通道字段必须带 omitempty —— 成功时不应出现空的 code/message。
func TestErrorChannelFieldsAreOmitempty(t *testing.T) {
	for _, typ := range outputs() {
		for _, name := range []string{"Code", "Message", "Hint"} {
			f, ok := typ.FieldByName(name)
			if !ok {
				continue
			}
			if !strings.Contains(f.Tag.Get("json"), "omitempty") {
				t.Errorf("%s.%s 应带 omitempty", typ.Name(), name)
			}
		}
	}
}

// ExecInput.PersistCwd 必须是 *bool ——
// 值类型无法区分"未传"与"显式传 false"，语义会丢失。
func TestPersistCwdIsPointer(t *testing.T) {
	f, ok := reflect.TypeOf(ExecInput{}).FieldByName("PersistCwd")
	if !ok {
		t.Fatal("ExecInput 缺少 PersistCwd 字段")
	}
	if f.Type.Kind() != reflect.Ptr {
		t.Errorf("PersistCwd 应为指针类型（区分未传与显式 false），实际 %s", f.Type)
	}
}

// InstallInput.Password 是废弃字段，必须显式声明 ——
// SDK 推断的 schema 带 additionalProperties=false，
// 未声明的字段会在进入 handler 前被直接拒绝整个调用。
func TestInstallInputDeclaresDeprecatedPassword(t *testing.T) {
	f, ok := reflect.TypeOf(InstallInput{}).FieldByName("Password")
	if !ok {
		t.Fatal("InstallInput 必须显式声明 Password（废弃字段），否则 schema 校验会拒掉调用")
	}
	desc := f.Tag.Get("jsonschema")
	if !strings.Contains(desc, "废弃") {
		t.Errorf("Password 的描述应说明它已废弃，实际: %s", desc)
	}
}

// StartInput.Host 与 ExecInput.Session / Command 是必填 ——
// 不带 omitempty。
func TestRequiredFieldsHaveNoOmitEmpty(t *testing.T) {
	required := map[reflect.Type][]string{
		reflect.TypeOf(StartInput{}):   {"Host"},
		reflect.TypeOf(ExecInput{}):    {"Session", "Command"},
		reflect.TypeOf(InstallInput{}): {"Host"},
	}

	for typ, fields := range required {
		for _, name := range fields {
			f, ok := typ.FieldByName(name)
			if !ok {
				t.Errorf("%s 缺少字段 %s", typ.Name(), name)
				continue
			}
			if strings.Contains(f.Tag.Get("json"), "omitempty") {
				t.Errorf("%s.%s 是必填字段，不应带 omitempty", typ.Name(), name)
			}
		}
	}
}

// ExecInput 的 cwd / env / timeout 等可选参数必须带 omitempty，
// 否则会污染 required 列表。
func TestOptionalExecFieldsAreOmitempty(t *testing.T) {
	for _, name := range []string{"Cwd", "Env", "TimeoutS", "MaxOutputBytes", "EnforceTimeout", "Root"} {
		f, ok := reflect.TypeOf(ExecInput{}).FieldByName(name)
		if !ok {
			t.Errorf("ExecInput 缺少字段 %s", name)
			continue
		}
		if !strings.Contains(f.Tag.Get("json"), "omitempty") {
			t.Errorf("ExecInput.%s 是可选字段，应带 omitempty", name)
		}
	}
}
