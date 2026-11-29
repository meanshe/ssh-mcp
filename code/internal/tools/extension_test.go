package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
)

// ---------------------------------------------------------------------------
// 超时三态语义
// ---------------------------------------------------------------------------

func TestResolveTimeoutMsThreeStates(t *testing.T) {
	cfg := &config.Config{ExecTimeout: 90 * time.Second}

	cases := []struct {
		name     string
		ms       *int
		timeoutS int
		cfg      *config.Config
		want     int
	}{
		{"未传走配置默认", nil, 0, cfg, 90000},
		{"显式 0 禁用上限", intPtr(0), 0, cfg, 0},
		{"正数覆盖配置", intPtr(5000), 0, cfg, 5000},
		{"timeoutMs 优先于 timeout_s", intPtr(3000), 7, cfg, 3000},
		{"无 timeoutMs 时 timeout_s 生效", nil, 7, cfg, 7000},
		{"负数回落默认值", intPtr(-1), 0, cfg, defaultExecTimeoutMs},
		{"nil 配置走硬编码默认", nil, 0, nil, defaultExecTimeoutMs},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveTimeoutMs(tc.ms, tc.timeoutS, tc.cfg)
			if got != tc.want {
				t.Errorf("resolveTimeoutMs() = %d, want %d", got, tc.want)
			}
		})
	}
}

func intPtr(v int) *int { return &v }

// ---------------------------------------------------------------------------
// 进程组包装
// ---------------------------------------------------------------------------

func TestWrapProcessGroupKeyProperties(t *testing.T) {
	script := wrapProcessGroup("echo hi", "/tmp/t.pgid", "/tmp/t.pid", "/tmp/t.meta")

	// 独立进程组：set -m 打开 job control。
	if !strings.Contains(script, "set -m") || !strings.Contains(script, "set +m") {
		t.Error("缺少 set -m / set +m，无法创建独立进程组")
	}
	// PID 必须记录 $child，不能是 wrapper 的 $$。
	if !strings.Contains(script, "echo $child >") {
		t.Error("PID 文件必须记录 $child")
	}
	if strings.Contains(script, "echo $$ >") {
		t.Error("PID 文件不能记录 wrapper 自身的 $$")
	}
	// 身份元数据：pgrp 取第 3 字段，starttime 取第 20 字段。
	if !strings.Contains(script, "ssh_mcp_pgrp=$3") || !strings.Contains(script, "ssh_mcp_start=${20}") {
		t.Error("身份元数据字段偏移不正确（应为 pgrp=$3, start=${20}）")
	}
	// wait 必须吞掉 Hangup 作业通知，同时透传真实退出码。
	if !strings.Contains(script, "wait $child 2>/dev/null") {
		t.Error("wait 未屏蔽 Hangup 作业通知")
	}
	if !strings.Contains(script, "exit $ssh_mcp_rc") {
		t.Error("未透传子进程真实退出码")
	}
	// 用子 shell 而非花括号组，避免命令中的 } 破坏语法。
	if !strings.Contains(script, "(\n") {
		t.Error("未使用子 shell 包装")
	}
}

// ---------------------------------------------------------------------------
// parentDir：相对路径不能返回 /
// ---------------------------------------------------------------------------

func TestParentDir(t *testing.T) {
	cases := map[string]string{
		"file.txt":      "",
		"a/file.txt":    "a",
		"/file.txt":     "/",
		"/a/b/file.txt": "/a/b",
		"a/b/":          "a/b", // 尾随斜杠：b 视为目录名，父级为 a/b
	}
	for path, want := range cases {
		if got := parentDir(path); got != want {
			t.Errorf("parentDir(%q) = %q, want %q", path, got, want)
		}
	}
}

// ---------------------------------------------------------------------------
// 排除模式匹配
// ---------------------------------------------------------------------------

func TestMatchExclude(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		want    bool
	}{
		{"*.log", "app.log", true},
		{"*.log", "sub/app.log", true}, // 无 / 的模式匹配任意层级 basename
		{"*.log", "app.txt", false},
		{"/var/log/**", "var/log/a/b.log", true},
		{"**/.git/**", "a/.git/config", true},
		{"docs/*.md", "docs/readme.md", true},
		{"docs/*.md", "docs/sub/readme.md", false},
		{"README.md", "README.md", true},
	}

	for _, tc := range cases {
		got := matchExclude(tc.pattern, tc.path)
		if got != tc.want {
			t.Errorf("matchExclude(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// 本地路径解析安全
// ---------------------------------------------------------------------------

func TestResolveLocalDirRelativeToRoot(t *testing.T) {
	root := t.TempDir()
	got, err := resolveLocalDir(root, "sub/dir")
	if err != nil {
		t.Fatalf("resolveLocalDir() 失败: %v", err)
	}
	want := root + string(filepath.Separator) + "sub" + string(filepath.Separator) + "dir"
	if got != want {
		t.Errorf("相对路径应相对镜像根解析: got %q, want %q", got, want)
	}
}

func TestResolveLocalDirRejectsEscape(t *testing.T) {
	root := t.TempDir()
	if _, err := resolveLocalDir(root, "../outside"); err == nil {
		t.Error("越界路径应被拒绝")
	}
}

func TestResolveLocalDirRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	link := root + string(filepath.Separator) + "escape"
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("当前文件系统不支持符号链接: %v", err)
	}
	if _, err := resolveLocalDir(root, "escape"); err == nil {
		t.Error("符号链接指向镜像根之外应被拒绝")
	}
}
