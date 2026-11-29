package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
)

// 默认上限。
const (
	defaultLsMaxEntries    = 500
	defaultCatMaxBytes     = 1048576
	defaultGrepMaxMatch    = 200
	defaultGlobMaxMatch    = 200
	defaultFileToolTimeout = 60 * time.Second
)

// ---------------------------------------------------------------------------
// ssh_ls
// ---------------------------------------------------------------------------

// LsHandler 实现 ssh_ls：列举远端目录。
//
// 实现方式是远端一次 find + stat，再在本地解析成结构化条目。
// 之所以不用 SFTP：很多板卡的 sshd 没开 sftp 子系统，
// 而 find/stat 是 busybox 必备工具，兼容性更好。
func LsHandler(ctx context.Context, rt *Runtime, in contracts.LsInput) (contracts.LsOutput, error) {
	out := contracts.LsOutput{Entries: []contracts.LsEntry{}}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failLs(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failLs(out, err)
	}
	defer unlock()

	path := in.Path
	if path == "" {
		path = sess.Cwd()
	}

	limit := in.MaxEntries
	if limit <= 0 {
		limit = defaultLsMaxEntries
	}

	// find 的输出格式：<type>|<size>|<mode>|<path>
	// 用 -printf 是 GNU 扩展，busybox find 不支持，因此改用
	// find + stat 的组合：find 输出路径，stat 输出类型/大小/权限。
	script := buildLsScript(path, in.All, in.Recursive)

	res, err := execOnRemote(ctx, sess, rt.Config, script, defaultFileToolTimeout, false, 0)
	if err != nil {
		return failLs(out, wrapExecError(err, sess))
	}
	if res.TimedOut {
		return failLs(out, mcperrors.New(mcperrors.CodeExecTimeout,
			"列举远端目录超时", "缩小目录范围，或去掉 recursive").WithDetail(res.Stderr))
	}
	if res.RC != 0 {
		return failLs(out, remoteError("列举目录", path, res.RC, res.Stderr))
	}

	out.Session = sess.ID()
	out.Path = path
	out.Entries = parseLsEntries(res.Stdout)
	out.Total = len(out.Entries)
	if out.Total > limit {
		out.Entries = out.Entries[:limit]
		out.Truncated = true
		out.Total = limit
	}
	out.OK = true
	return out, nil
}

// buildLsScript 生成列举目录的远端脚本。
//
// 每行输出 "type|size|mode|path"。
//
// 关键点：
//   - 用 find ... -exec sh -c '...' sh {} + 逐个处理路径。
//     不能用 find -print0 | while IFS= read -r -d ”：read 的 -d 选项
//     是 bash 扩展，dash / busybox ash 会报 "read: Illegal option -d"。
//     也不能用 for p in $(find ...)：路径含空格时会被拆成多个词。
//   - 用 stat -c 而不是 stat -f：前者是 GNU coreutils 与 busybox 的共同语法，
//     后者是 BSD 语法，在 Linux 上不可用。
//   - 不使用 find -printf：那是 GNU 扩展，busybox find 不支持。
//   - 隐藏项过滤放在 shell 里判断，不用 find 的 -name，避免大小写与通配差异。
func buildLsScript(path string, all, recursive bool) string {
	depth := "-maxdepth 1"
	if recursive {
		depth = ""
	}
	return fmt.Sprintf(`find %s %s -exec sh -c '
for p do
  [ "$p" = %s ] && continue
  b=${p##*/}
  case "$b" in .*) [ %s = 1 ] || continue ;; esac
  if [ -d "$p" ]; then t=d; sz=0; else t=f; sz=$(stat -c %%s "$p" 2>/dev/null || echo 0); fi
  md=$(stat -c %%a "$p" 2>/dev/null || echo 0)
  printf "%%s|%%s|%%s|%%s\n" "$t" "$sz" "$md" "$p"
done
' sh {} + 2>/dev/null`, shellQuote(path), depth, shellQuote(path), boolFlag(all))
}

// boolFlag 把布尔值渲染成 shell 的 1/0。
func boolFlag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// parseLsEntries 解析 ls 脚本的输出。
func parseLsEntries(stdout string) []contracts.LsEntry {
	entries := make([]contracts.LsEntry, 0, 16)
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 4)
		if len(parts) < 4 {
			continue
		}
		size := int64(0)
		fmt.Sscanf(parts[1], "%d", &size)
		entries = append(entries, contracts.LsEntry{
			Name:  parts[3],
			Path:  parts[3],
			Size:  size,
			Mode:  parts[2],
			IsDir: parts[0] == "d",
		})
	}
	return entries
}

// failLs 填充错误字段并返回错误。
func failLs(out contracts.LsOutput, err error) (contracts.LsOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}

// ---------------------------------------------------------------------------
// ssh_cat
// ---------------------------------------------------------------------------

// CatHandler 实现 ssh_cat：读取远端文件内容。
func CatHandler(ctx context.Context, rt *Runtime, in contracts.CatInput) (contracts.CatOutput, error) {
	out := contracts.CatOutput{}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failCat(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failCat(out, err)
	}
	defer unlock()

	if in.Path == "" {
		return failCat(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"path 不能为空", "传入要读取的远端文件路径"))
	}

	maxBytes := in.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultCatMaxBytes
	}

	// 先判断存在性与类型，避免把目录当成文件读出一堆乱码。
	checkScript := fmt.Sprintf(`if [ -d %s ]; then echo DIR; elif [ -f %s ]; then echo FILE; elif [ -e %s ]; then echo OTHER; else echo MISSING; fi`,
		shellQuote(in.Path), shellQuote(in.Path), shellQuote(in.Path))

	check, err := execOnRemote(ctx, sess, rt.Config, checkScript, defaultFileToolTimeout, false, 0)
	if err != nil {
		return failCat(out, wrapExecError(err, sess))
	}
	switch strings.TrimSpace(check.Stdout) {
	case "DIR":
		return failCat(out, mcperrors.New(mcperrors.CodeIsDir,
			fmt.Sprintf("%s 是目录", in.Path),
			"用 ssh_ls 列举目录内容"))
	case "MISSING":
		return failCat(out, mcperrors.New(mcperrors.CodeFileNotFound,
			fmt.Sprintf("文件不存在：%s", in.Path),
			"确认路径拼写，或用 ssh_glob 查找"))
	case "OTHER":
		return failCat(out, mcperrors.New(mcperrors.CodeInvalidArg,
			fmt.Sprintf("%s 不是普通文件", in.Path),
			"只能读取普通文件；管道、设备节点请用 ssh_exec"))
	}

	content, truncated, err := readRemoteFile(ctx, sess, rt.Config, in.Path, maxBytes)
	if err != nil {
		return failCat(out, err)
	}

	if in.LineNumber {
		content = numberLines(content)
	}

	out.OK = true
	out.Session = sess.ID()
	out.Path = in.Path
	out.Content = content
	out.Bytes = len(content)
	out.Truncated = truncated
	return out, nil
}

// readRemoteFile 读取远端文件的前 maxBytes 字节。
//
// 用 head -c 截断而不是 cat，避免大文件把整份内容拉回本地。
func readRemoteFile(
	ctx context.Context,
	sess *session.Session,
	cfg *config.Config,
	path string,
	maxBytes int,
) (string, bool, error) {
	script := fmt.Sprintf("head -c %d %s 2>/dev/null", maxBytes, shellQuote(path))
	res, err := execOnRemote(ctx, sess, cfg, script, defaultFileToolTimeout, false, maxBytes+1024)
	if err != nil {
		return "", false, wrapExecError(err, sess)
	}
	if res.TimedOut {
		return "", false, mcperrors.New(mcperrors.CodeExecTimeout,
			"读取远端文件超时", "缩小文件大小或调大 timeoutMs")
	}

	// 用远端 stat 判断文件是否比读取上限更大，从而准确标记截断。
	sizeScript := fmt.Sprintf("stat -c %%s %s 2>/dev/null || echo 0", shellQuote(path))
	sizeRes, err := execOnRemote(ctx, sess, cfg, sizeScript, defaultFileToolTimeout, false, 64)
	total := int64(0)
	if err == nil {
		fmt.Sscanf(strings.TrimSpace(sizeRes.Stdout), "%d", &total)
	}
	return res.Stdout, total > int64(maxBytes), nil
}

// numberLines 给每行加行号前缀。
func numberLines(s string) string {
	lines := strings.Split(s, "\n")
	var b strings.Builder
	for i, l := range lines {
		if i == len(lines)-1 && l == "" {
			break
		}
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, l)
	}
	return b.String()
}

// failCat 填充错误字段并返回错误。
func failCat(out contracts.CatOutput, err error) (contracts.CatOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
