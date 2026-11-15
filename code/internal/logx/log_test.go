package logx

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"testing"
)

// capture 把日志输出重定向到 buffer，返回恢复函数。
func capture(t *testing.T) (*bytes.Buffer, func()) {
	t.Helper()

	var buf bytes.Buffer
	SetOutput(&buf)
	return &buf, func() { SetOutput(os.Stderr) }
}

// ---------------------------------------------------------------------------
// stdout 纯净性：日志绝不写 stdout
// ---------------------------------------------------------------------------

// 关键约束：MCP stdio 传输独占 stdout。
// 本包所有输出必须走 stderr，写 stdout 一行就会破坏协议。
func TestLoggingNeverWritesToStdout(t *testing.T) {
	// 用管道接管 stdout，捕获任何泄漏。
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建管道失败: %v", err)
	}
	os.Stdout = w

	buf, restore := capture(t)
	Init("debug")
	Debug("d", "k", "v")
	Info("i")
	Warn("w")
	Error("e")
	restore()

	_ = w.Close()
	os.Stdout = orig

	var leaked bytes.Buffer
	_, _ = leaked.ReadFrom(r)
	_ = r.Close()

	if leaked.Len() != 0 {
		t.Fatalf("日志泄漏到 stdout: %q", leaked.String())
	}
	if buf.Len() == 0 {
		t.Fatal("日志应写入 stderr 目标")
	}
}

// ---------------------------------------------------------------------------
// 级别过滤
// ---------------------------------------------------------------------------

func TestLevelFiltering(t *testing.T) {
	buf, restore := capture(t)
	defer restore()

	Init("warn")
	Debug("debug-msg")
	Info("info-msg")
	Warn("warn-msg")
	Error("error-msg")

	out := buf.String()
	if strings.Contains(out, "debug-msg") {
		t.Error("warn 级别下不应输出 debug")
	}
	if strings.Contains(out, "info-msg") {
		t.Error("warn 级别下不应输出 info")
	}
	if !strings.Contains(out, "warn-msg") {
		t.Error("warn 级别应输出 warn")
	}
	if !strings.Contains(out, "error-msg") {
		t.Error("warn 级别应输出 error")
	}
}

func TestInvalidLevelKeepsPrevious(t *testing.T) {
	buf, restore := capture(t)
	defer restore()

	Init("error")
	Init("nonexistent") // 无效级别应被忽略

	Info("should-not-appear")
	if strings.Contains(buf.String(), "should-not-appear") {
		t.Error("无效级别不应改变当前级别")
	}
}

// ---------------------------------------------------------------------------
// 输出格式
// ---------------------------------------------------------------------------

func TestLogFormatIncludesLevelAndKeyValues(t *testing.T) {
	buf, restore := capture(t)
	defer restore()

	Init("info")
	Info("连接建立", "host", "10.0.0.1", "port", 22)

	out := buf.String()
	if !strings.Contains(out, "[INFO]") {
		t.Errorf("应含级别标记，实际: %s", out)
	}
	if !strings.Contains(out, "连接建立") {
		t.Errorf("应含消息文本，实际: %s", out)
	}
	if !strings.Contains(out, "host=10.0.0.1") {
		t.Errorf("应含键值对，实际: %s", out)
	}
	if !strings.Contains(out, "port=22") {
		t.Errorf("应含键值对，实际: %s", out)
	}
	if !strings.HasSuffix(out, "\n") {
		t.Error("日志应以换行结尾")
	}
}

// 奇数个 kv 参数不应 panic。
func TestOddKeyValueCountDoesNotPanic(t *testing.T) {
	buf, restore := capture(t)
	defer restore()

	Init("info")
	Info("msg", "lonely")

	if !strings.Contains(buf.String(), "msg") {
		t.Errorf("应仍能输出消息，实际: %s", buf.String())
	}
}

// ---------------------------------------------------------------------------
// 并发安全
// ---------------------------------------------------------------------------

func TestConcurrentLoggingIsSafe(t *testing.T) {
	buf, restore := capture(t)
	defer restore()

	Init("info")

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				Info("并发", "i", i, "j", j)
			}
		}(i)
	}
	wg.Wait()

	lines := strings.Count(buf.String(), "\n")
	if lines != 400 {
		t.Errorf("应有 400 行日志，实际 %d", lines)
	}
}
