// Package version 集中存放构建期注入的版本信息。
//
// 独立成包是为了避免循环依赖：
// internal/cli（命令行）与 internal/mcp（协议层）都要用同一份版本号，
// 若各自定义就会漂移。
//
// 编译期注入方式：
//
//	go build -ldflags "-X github.com/meanshe/ssh-mcp/internal/version.Version=0.4.0"
package version

// Version 是 ssh-mcp 的版本号。
//
// 未注入时回落到下面的默认值。
var Version = "0.4.0"

// Commit 是构建时的 git commit，由 -ldflags 注入。
var Commit = "dev"

// BuildTime 是构建时间，由 -ldflags 注入。
var BuildTime = "unknown"
