// Package cli 实现 ssh-mcp 的命令行入口。
//
// 本包只做「装配 + 参数解析」，不含协议逻辑：
// 各子命令最终都回到 internal/mcp 的 Server 装配逻辑。
package cli

import (
	"fmt"
	"runtime"

	"github.com/meanshe/ssh-mcp/internal/version"
)

// Version 是 ssh-mcp 的版本号。
//
// 由编译期通过 -ldflags "-X github.com/meanshe/ssh-mcp/internal/version.Version=..." 注入；
// 未注入时回落到 internal/version 的默认值。
var Version = version.Version

// Commit 是构建时的 git commit，同样由 -ldflags 注入。
var Commit = version.Commit

// BuildTime 是构建时间，由 -ldflags 注入。
var BuildTime = version.BuildTime

// VersionInfo 是 `ssh-mcp version` 的结构化输出。
type VersionInfo struct {
	Version   string `json:"version" yaml:"version"`
	Commit    string `json:"commit" yaml:"commit"`
	BuildTime string `json:"build_time" yaml:"build_time"`
	GoVersion string `json:"go_version" yaml:"go_version"`
	Platform  string `json:"platform" yaml:"platform"`
}

// Current 返回当前构建的版本信息。
func Current() VersionInfo {
	return VersionInfo{
		Version:   Version,
		Commit:    Commit,
		BuildTime: BuildTime,
		GoVersion: runtime.Version(),
		Platform:  fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
	}
}
