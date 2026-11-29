package tools

import (
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// U8 / U9：命令构造与 env 校验
// ---------------------------------------------------------------------------

// shellQuote 必须能安全包裹任意字符串，包括单引号。
func TestShellQuote(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "''"},
		{"abc", "'abc'"},
		{"a b", "'a b'"},
		{"it's", `'it'\''s'`},
		{"'; rm -rf /", `''\''; rm -rf /'`},
		{"$(whoami)", "'$(whoami)'"},
		{"`id`", "'`id`'"},
	}

	for _, c := range cases {
		got := shellQuote(c.in)
		if got != c.want {
			t.Errorf("shellQuote(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

// validateEnv 必须接受合法键、拒绝非法键。
func TestValidateEnv(t *testing.T) {
	valid := []map[string]string{
		{},
		{"PATH": "/bin"},
		{"_UNDERSCORE": "1"},
		{"A1": "x", "b_2": "y"},
	}
	for _, env := range valid {
		if err := validateEnv(env); err != nil {
			t.Errorf("合法 env %v 被拒: %v", env, err)
		}
	}

	invalid := []map[string]string{
		{"1BAD": "x"},
		{"has space": "x"},
		{"has-dash": "x"},
		{"has.dot": "x"},
		{"has/slash": "x"},
		{"": "x"},
	}
	for _, env := range invalid {
		if err := validateEnv(env); err == nil {
			t.Errorf("非法 env %v 应被拒", env)
		}
	}
}

// buildCommand 必须正确处理 cwd、env、root 与超时。
func TestBuildCommand(t *testing.T) {
	t.Run("cwd 失败返回 250", func(t *testing.T) {
		got := buildCommand("/no/such/dir", nil, "echo hi", false, 0, false)
		if !strings.Contains(got, "exit 250") {
			t.Errorf("cwd 不可用时应返回 250，实际:\n%s", got)
		}
		if !strings.Contains(got, "cd '/no/such/dir'") {
			t.Errorf("应包含 cd 语句，实际:\n%s", got)
		}
	})

	t.Run("cwd 为 ~ 时用 $HOME 而非字面 tilde", func(t *testing.T) {
		// cd '~' 不会做 tilde 展开（单引号阻断），必须改写成 $HOME。
		got := buildCommand("~", nil, "echo hi", false, 0, false)
		if !strings.Contains(got, `cd "$HOME"`) {
			t.Errorf("cwd ~ 应展开为 $HOME，实际:\n%s", got)
		}
		if strings.Contains(got, "cd '~'") {
			t.Errorf("不应使用字面 tilde，实际:\n%s", got)
		}
	})

	t.Run("cwd 为 ~/ 子路径时保留剩余部分并转义", func(t *testing.T) {
		got := buildCommand("~/my dir", nil, "echo hi", false, 0, false)
		if !strings.Contains(got, `cd "$HOME"/'my dir'`) {
			t.Errorf("cwd ~/my dir 应展开为 $HOME 并转义剩余部分，实际:\n%s", got)
		}
	})

	t.Run("cwd 为普通路径时仍用单引号防注入", func(t *testing.T) {
		got := buildCommand("/tmp; rm -rf /", nil, "echo hi", false, 0, false)
		if !strings.Contains(got, `cd '/tmp; rm -rf /'`) {
			t.Errorf("普通路径应被单引号包裹，实际:\n%s", got)
		}
	})

	t.Run("env 按字典序输出", func(t *testing.T) {
		got := buildCommand("", map[string]string{"Z": "1", "A": "2", "M": "3"}, "echo", false, 0, false)
		iA := strings.Index(got, "export A=")
		iM := strings.Index(got, "export M=")
		iZ := strings.Index(got, "export Z=")
		if iA < 0 || iM < 0 || iZ < 0 {
			t.Fatalf("env 未全部导出，实际:\n%s", got)
		}
		if !(iA < iM && iM < iZ) {
			t.Errorf("env 未按字典序输出，实际:\n%s", got)
		}
	})

	t.Run("env 值被引号包裹", func(t *testing.T) {
		got := buildCommand("", map[string]string{"V": "a b"}, "echo", false, 0, false)
		if !strings.Contains(got, "export V='a b'") {
			t.Errorf("env 值应被引号包裹，实际:\n%s", got)
		}
	})

	t.Run("root 前缀 sudo -n", func(t *testing.T) {
		got := buildCommand("", nil, "id", false, 0, true)
		if !strings.Contains(got, "sudo -n id") {
			t.Errorf("root 应加 sudo -n 前缀，实际:\n%s", got)
		}
	})

	t.Run("enforce_timeout 包裹远端 timeout", func(t *testing.T) {
		got := buildCommand("", nil, "sleep 100", true, 30, false)
		if !strings.Contains(got, "timeout -k 2s 30s sh -c") {
			t.Errorf("应包含远端 timeout，实际:\n%s", got)
		}
		if !strings.Contains(got, "'sleep 100'") {
			t.Errorf("命令应被引号包裹，实际:\n%s", got)
		}
	})

	t.Run("非 enforce_timeout 不加 timeout", func(t *testing.T) {
		got := buildCommand("", nil, "echo hi", false, 30, false)
		if strings.Contains(got, "timeout -k") {
			t.Errorf("非 enforce_timeout 不应加 timeout，实际:\n%s", got)
		}
		if !strings.HasSuffix(got, "echo hi\n") {
			t.Errorf("应原样追加命令，实际:\n%q", got)
		}
	})

	t.Run("相同输入生成相同脚本", func(t *testing.T) {
		env := map[string]string{"A": "1", "B": "2", "C": "3"}
		g1 := buildCommand("/tmp", env, "echo", true, 10, false)
		g2 := buildCommand("/tmp", map[string]string{"C": "3", "B": "2", "A": "1"}, "echo", true, 10, false)
		if g1 != g2 {
			t.Errorf("相同输入应生成相同脚本:\n%s\n---\n%s", g1, g2)
		}
	})
}

// resolveTimeout 归一化超时。
func TestResolveTimeout(t *testing.T) {
	cases := []struct {
		requested int
		fallback  int
		want      int
	}{
		{30, 60, 30},
		{0, 60, 60},
		{0, 0, 60},
		{-5, 60, 60},
	}
	for _, c := range cases {
		if got := resolveTimeout(c.requested, c.fallback); got != c.want {
			t.Errorf("resolveTimeout(%d,%d) = %d，期望 %d", c.requested, c.fallback, got, c.want)
		}
	}
}

// defaultCwd 未指定时回落到 "~"。
func TestDefaultCwd(t *testing.T) {
	if got := defaultCwd(""); got != "~" {
		t.Errorf("defaultCwd(\"\") = %q，期望 ~", got)
	}
	if got := defaultCwd("/tmp"); got != "/tmp" {
		t.Errorf("defaultCwd(\"/tmp\") = %q，期望 /tmp", got)
	}
}

// ---------------------------------------------------------------------------
// 回归：ssh_grep 的 sed 规范化脚本
// ---------------------------------------------------------------------------

// buildGrepScript 必须输出 path|line|text，且用单反斜杠反向引用。
// 历史缺陷：替换串写成 |\\1|\\2|（双反斜杠 + 前导 |），
// sed 把 \\1 当字面量、前导 | 让首段为空，解析出 path="" line=0。
func TestBuildGrepScriptNormalization(t *testing.T) {
	got := buildGrepScript("/var/log", "ERROR", true, false)

	// 反向引用必须是单反斜杠，写成 \\1 会被 sed 当字面反斜杠+1。
	if strings.Contains(got, `\\1`) || strings.Contains(got, `\\2`) {
		t.Errorf("sed 替换串不应出现双反斜杠反向引用，实际:\n%s", got)
	}
	want := `sed 's/^\([^:]*\):\([0-9][0-9]*\):/\1|\2|/'`
	if !strings.Contains(got, want) {
		t.Errorf("应包含正确的 sed 规范化片段 %q，实际:\n%s", want, got)
	}
}

// parseGrepMatches 必须把 path|line|text 正确拆开；
// 对历史缺陷输出 |\\1|\\2|line2 应彻底丢弃（path 空、行号 0）。
func TestParseGrepMatches(t *testing.T) {
	stdout := "/var/log/app.log|12|ERROR disk full\n/etc/hosts|3|127.0.0.1 localhost\n"
	got := parseGrepMatches(stdout)
	if len(got) != 2 {
		t.Fatalf("期望 2 条匹配，实际 %d: %+v", len(got), got)
	}
	if got[0].Path != "/var/log/app.log" || got[0].Line != 12 || got[0].Text != "ERROR disk full" {
		t.Errorf("第 1 条解析错误: %+v", got[0])
	}
	if got[1].Path != "/etc/hosts" || got[1].Line != 3 || got[1].Text != "127.0.0.1 localhost" {
		t.Errorf("第 2 条解析错误: %+v", got[1])
	}
}

// ---------------------------------------------------------------------------
// 回归：文件工具路径的 ~ 展开
// ---------------------------------------------------------------------------

// buildLsScript / buildGrepScript / buildGlobScript 的 path 都必须经 quoteCwd，
// 否则单引号阻断 tilde 展开，把字面 "~/..." 当目录名，导致默认 cwd 下工具全失败。
func TestFileToolPathsExpandTilde(t *testing.T) {
	ls := buildLsScript("~", false, false)
	if strings.Contains(ls, `'/tmp'`) || strings.Contains(ls, `'~'`) {
		t.Errorf("buildLsScript 不应把 ~ 用单引号包成字面量，实际:\n%s", ls)
	}
	if !strings.Contains(ls, `"$HOME"`) {
		t.Errorf("buildLsScript 应把 ~ 展开为 $HOME，实际:\n%s", ls)
	}

	grep := buildGrepScript("~/logs", "x", false, false)
	if strings.Contains(grep, `'~/logs'`) {
		t.Errorf("buildGrepScript 应展开 ~/logs，实际:\n%s", grep)
	}
	if !strings.Contains(grep, `"$HOME"/'logs'`) {
		t.Errorf("buildGrepScript 应把 ~/logs 展开为 $HOME/'logs'，实际:\n%s", grep)
	}

	glob := buildGlobScript("~", "*.go")
	if strings.Contains(glob, `'~'`) {
		t.Errorf("buildGlobScript 不应把 ~ 用单引号包成字面量，实际:\n%s", glob)
	}
	if !strings.Contains(glob, `"$HOME"`) {
		t.Errorf("buildGlobScript 应把 ~ 展开为 $HOME，实际:\n%s", glob)
	}
}
