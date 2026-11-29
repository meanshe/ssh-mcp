package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
)

// ---------------------------------------------------------------------------
// ssh_grep
// ---------------------------------------------------------------------------

// GrepHandler 实现 ssh_grep：搜索远端文件内容。
//
// 用远端 grep -rn 实现，输出格式固定为
// "path:line:text"，其中 path 与 line 之间用一个不可见分隔符标记，
// 避免 path 本身含冒号时解析错位。
func GrepHandler(ctx context.Context, rt *Runtime, in contracts.GrepInput) (contracts.GrepOutput, error) {
	out := contracts.GrepOutput{Matches: []contracts.GrepMatch{}}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failGrep(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failGrep(out, err)
	}
	defer unlock()

	if in.Pattern == "" {
		return failGrep(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"pattern 不能为空", "传入要搜索的正则表达式"))
	}

	maxMatches := in.MaxMatches
	if maxMatches <= 0 {
		maxMatches = defaultGrepMaxMatch
	}

	path := in.Path
	if path == "" {
		path = sess.Cwd()
	}

	script := buildGrepScript(path, in.Pattern, in.Fixed, in.IgnoreCase)

	// 输出上限给足：每条匹配约 200 字节，留 2 倍余量。
	res, err := execOnRemote(ctx, sess, rt.Config, script, defaultFileToolTimeout, false, maxMatches*512)
	if err != nil {
		return failGrep(out, wrapExecError(err, sess))
	}
	if res.TimedOut {
		return failGrep(out, mcperrors.New(mcperrors.CodeExecTimeout,
			"搜索远端文件超时", "缩小搜索范围，或改用更具体的 path").WithDetail(res.Stderr))
	}
	// grep 无匹配时退出码为 1，属于正常结果而非错误。
	if res.RC != 0 && res.RC != 1 {
		return failGrep(out, remoteError("搜索", path, res.RC, res.Stderr))
	}

	out.Session = sess.ID()
	out.Pattern = in.Pattern
	out.Matches = parseGrepMatches(res.Stdout)
	out.Total = len(out.Matches)
	if out.Total > maxMatches {
		out.Matches = out.Matches[:maxMatches]
		out.Truncated = true
		out.Total = maxMatches
	}
	out.OK = true
	return out, nil
}

// buildGrepScript 生成远端 grep 脚本。
//
// -F 表示字面量匹配，-i 忽略大小写，-r 递归，-n 带行号。
// 用 -- 分隔选项与路径，避免路径以 - 开头时被当成选项。
//
// 输出被规范化成 "path|line|text"：grep 原生输出是 "path:line:text"，
// 而路径本身可能含冒号，直接切分会错位。这里用 sed 把第一个冒号
// 之前的路径与后面的行号分开，其余冒号原样保留在正文里。
func buildGrepScript(path, pattern string, fixed, ignoreCase bool) string {
	opts := "-rnH"
	if fixed {
		opts += "F"
	}
	if ignoreCase {
		opts += "i"
	}
	// sed 脚本在 shell 单引号内，反斜杠原样传给 sed，必须用单反斜杠 \1 / \2
	// 才是反向引用；写成 \\1 会被当成字面反斜杠+1。替换串也不能带前导 |，
	// 否则 parseGrepMatches 按 | 切分后首段为空，path 丢失。
	// 正确输出格式：path|line|text。
	return fmt.Sprintf(`grep %s -- %s %s 2>/dev/null | sed 's/^\([^:]*\):\([0-9][0-9]*\):/\1|\2|/' || true`,
		opts, shellQuote(pattern), quoteCwd(path))
}

// parseGrepMatches 解析 grep 输出。
//
// 远端脚本已经把每行规范化成 "path|line|text"，
// 这里按第一个和第二个 | 切分，剩下的都算正文。
func parseGrepMatches(stdout string) []contracts.GrepMatch {
	matches := make([]contracts.GrepMatch, 0, 16)
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		if len(parts) < 3 {
			continue
		}
		lineNo := 0
		fmt.Sscanf(parts[1], "%d", &lineNo)
		matches = append(matches, contracts.GrepMatch{
			Path: parts[0],
			Line: lineNo,
			Text: parts[2],
		})
	}
	return matches
}

// failGrep 填充错误字段并返回错误。
func failGrep(out contracts.GrepOutput, err error) (contracts.GrepOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}

// ---------------------------------------------------------------------------
// ssh_glob
// ---------------------------------------------------------------------------

// GlobHandler 实现 ssh_glob：按模式查找远端文件。
//
// 用远端 find + shell 的 case 匹配实现，不依赖 find -name 的通配能力，
// 因此支持 ** 这类递归通配。
func GlobHandler(ctx context.Context, rt *Runtime, in contracts.GlobInput) (contracts.GlobOutput, error) {
	out := contracts.GlobOutput{Matches: []string{}}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failGlob(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failGlob(out, err)
	}
	defer unlock()

	if in.Pattern == "" {
		return failGlob(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"pattern 不能为空", "传入匹配模式，如 *.log"))
	}

	maxMatches := in.MaxMatches
	if maxMatches <= 0 {
		maxMatches = defaultGlobMaxMatch
	}

	root := in.Path
	if root == "" {
		root = sess.Cwd()
	}

	script := buildGlobScript(root, in.Pattern)

	res, err := execOnRemote(ctx, sess, rt.Config, script, defaultFileToolTimeout, false, maxMatches*512)
	if err != nil {
		return failGlob(out, wrapExecError(err, sess))
	}
	if res.TimedOut {
		return failGlob(out, mcperrors.New(mcperrors.CodeExecTimeout,
			"查找远端文件超时", "缩小查找范围，或指定更具体的 path").WithDetail(res.Stderr))
	}
	if res.RC != 0 {
		return failGlob(out, remoteError("查找文件", root, res.RC, res.Stderr))
	}

	out.Session = sess.ID()
	out.Pattern = in.Pattern
	out.Matches = parseGlobMatches(res.Stdout)
	out.Total = len(out.Matches)
	if out.Total > maxMatches {
		out.Matches = out.Matches[:maxMatches]
		out.Truncated = true
		out.Total = maxMatches
	}
	out.OK = true
	return out, nil
}

// buildGlobScript 生成远端查找脚本。
//
// 把 glob 模式转成 shell 的 case 模式：
//   - **  → *（递归匹配任意层级）
//   - *   → *（单层匹配）
//   - ?   → ?（单字符）
//
// 同时匹配完整路径与文件名，因此 "*.log" 既能命中 "/var/log/a.log"，
// 也能命中当前目录下的 "a.log"。
//
// 路径遍历用 find -exec sh -c '...' sh {} + 而不是 find -print0 | while read -d ”：
// read 的 -d 选项是 bash 扩展，dash / busybox ash 不支持。
func buildGlobScript(root, pattern string) string {
	shellPattern := globToShellPattern(pattern)
	return fmt.Sprintf(`find %s -type f -exec sh -c '
for p do
  b=${p##*/}
  m=0
  case "$p" in %s) m=1 ;; esac
  if [ "$m" = 0 ]; then case "$b" in %s) m=1 ;; esac; fi
  [ "$m" = 1 ] && printf "%%s\n" "$p"
done
' sh {} + 2>/dev/null`, quoteCwd(root), shellPattern, shellPattern)
}

// globToShellPattern 把 glob 模式转成 shell case 模式。
//
// 转义规则：只保留 * ? 与路径分隔符，其余元字符用反斜杠转义，
// 防止用户传入的 [] {} 等被 shell 当成模式语法。
func globToShellPattern(pattern string) string {
	var b strings.Builder
	for _, r := range pattern {
		switch r {
		case '*', '?', '/':
			b.WriteRune(r)
		case '[', ']', '{', '}', '!', '\\', ' ', '(', ')', '|', '&', ';', '$', '`', '"', '\'', '<', '>':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// parseGlobMatches 解析 glob 脚本输出。
func parseGlobMatches(stdout string) []string {
	out := make([]string, 0, 16)
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	return out
}

// failGlob 填充错误字段并返回错误。
func failGlob(out contracts.GlobOutput, err error) (contracts.GlobOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
