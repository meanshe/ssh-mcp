package tools

import (
	"os"
	"regexp"
	"testing"
)

// 回归：文件上传不能用进程组包装。
//
// 根因：wrapProcessGroup 把命令放进后台子 shell `( cmd ) &`。在 busybox ash / dash
// 下，`set -m` 的后台作业 stdin 被重定向到 /dev/null；上传用 `cat > file` 从
// stdin 读内容，于是 cat 立刻读到 EOF、写出 0 字节文件却返回 rc=0（假成功）。
// 实测：Alpine 3.23 / busybox ash 下 wrap=true 得 0 字节，wrap=false 得完整内容。
//
// 这里用源码断言锁死参数，防止未来误改回 true 重新引入假成功。
func TestUploadDoesNotWrapProcessGroup(t *testing.T) {
	data, err := os.ReadFile("push.go")
	if err != nil {
		t.Fatalf("读取 push.go 失败: %v", err)
	}
	// 匹配 execWithInput(... f, <timeout>, <wrap>)：wrap 必须是 false。
	re := regexp.MustCompile(`execWithInput\([^)]*,\s*f\s*,\s*defaultFileToolTimeout\s*,\s*(true|false)\s*\)`)
	m := re.FindSubmatch(data)
	if m == nil {
		t.Fatalf("未找到 uploadLocalFile 的 execWithInput 调用，测试需更新")
	}
	if string(m[1]) != "false" {
		t.Errorf("文件上传的 wrap 参数必须为 false（否则 busybox 下写 0 字节），实际为 %s", m[1])
	}
}
