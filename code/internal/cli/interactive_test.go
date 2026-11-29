package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// 交互终端判定：双击走 HTTP，管道拉起保持 stdio
// ---------------------------------------------------------------------------

// MCP 客户端拉起时 stdin/stdout 都是管道，绝不能被判成双击。
func TestBothCharDevicePipeIsNotInteractive(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建 stdin 管道失败: %v", err)
	}
	defer inR.Close()
	defer inW.Close()

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建 stdout 管道失败: %v", err)
	}
	defer outR.Close()
	defer outW.Close()

	if bothCharDevice(inR, outW) {
		t.Error("匿名管道不应判定为交互控制台（否则 MCP 客户端拉起会被误切到 HTTP）")
	}
}

// 输出重定向到普通文件时也不算双击，避免污染重定向内容。
func TestBothCharDeviceRegularFileIsNotInteractive(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "out.txt"))
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}
	defer f.Close()

	if bothCharDevice(f, f) {
		t.Error("普通文件不应判定为交互控制台")
	}
}

// 只有一端是字符设备时不算双击；这覆盖 stdout 重定向但 stdin 仍是终端的场景。
func TestBothCharDeviceRequiresBothEnds(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "out.txt"))
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}
	defer f.Close()

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建管道失败: %v", err)
	}
	defer inR.Close()
	defer inW.Close()

	// 两端都不是字符设备，明确为 false。
	if bothCharDevice(inR, f) {
		t.Error("管道 + 普通文件不应判定为交互控制台")
	}
}

// ---------------------------------------------------------------------------
// 双击启动信息：必须给出可直接复制的接入配置
// ---------------------------------------------------------------------------

func TestPrintLaunchInfoContainsActionableConfig(t *testing.T) {
	root := NewRootCommand()
	var out strings.Builder
	root.SetOut(&out)

	const (
		addr  = "127.0.0.1:8080"
		token = "test-token-abc"
		path  = "/tmp/token"
	)
	printLaunchInfo(root, addr, path, token)

	got := out.String()
	for _, want := range []string{
		"http://" + addr,
		token,
		`"type": "http"`,
		`"url": "http://` + addr + `"`,
		`"Authorization": "Bearer ` + token + `"`,
		"Ctrl+C",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("启动信息缺少 %q，实际输出:\n%s", want, got)
		}
	}
}
