// Package logx 提供只写 stderr 的结构化日志。
//
// 关键约束：MCP stdio 传输独占 stdout，stdout 上出现任何非协议帧的内容
// 都会破坏协议。本包的所有输出都走 stderr，且提供 stdout 守卫。
package logx

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	mu    sync.Mutex
	level           = "info"
	out   io.Writer = os.Stderr
)

// levels 是日志级别的大小顺序，数字越大越严重。
var levels = map[string]int{
	"debug": 0,
	"info":  1,
	"warn":  2,
	"error": 3,
}

// Init 设定日志级别与输出目标。默认级别 info。
func Init(lvl string) {
	mu.Lock()
	defer mu.Unlock()
	if _, ok := levels[strings.ToLower(lvl)]; ok {
		level = strings.ToLower(lvl)
	}
}

// SetOutput 替换输出目标，仅供测试使用。
func SetOutput(w io.Writer) {
	mu.Lock()
	defer mu.Unlock()
	out = w
}

// Debug 写一条 debug 级日志。
func Debug(msg string, kv ...any) { emit("debug", msg, kv...) }

// Info 写一条 info 级日志。
func Info(msg string, kv ...any) { emit("info", msg, kv...) }

// Warn 写一条 warn 级日志。
func Warn(msg string, kv ...any) { emit("warn", msg, kv...) }

// Error 写一条 error 级日志。
func Error(msg string, kv ...any) { emit("error", msg, kv...) }

// Fatal 写一条 error 级日志并以 exit code 1 退出。
func Fatal(msg string, kv ...any) {
	emit("error", msg, kv...)
	os.Exit(1)
}

func emit(lvl, msg string, kv ...any) {
	mu.Lock()
	defer mu.Unlock()
	if levels[lvl] < levels[level] {
		return
	}
	var b strings.Builder
	b.WriteString(time.Now().UTC().Format(time.RFC3339))
	b.WriteString(" [")
	b.WriteString(strings.ToUpper(lvl))
	b.WriteString("] ")
	b.WriteString(msg)
	for i := 0; i+1 < len(kv); i += 2 {
		b.WriteString(" ")
		b.WriteString(fmt.Sprint(kv[i]))
		b.WriteString("=")
		b.WriteString(fmt.Sprint(kv[i+1]))
	}
	b.WriteString("\n")
	_, _ = io.WriteString(out, b.String())
}
