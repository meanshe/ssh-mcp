package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
)

// ---------------------------------------------------------------------------
// ssh_write
// ---------------------------------------------------------------------------

// WriteHandler 实现 ssh_write：写入远端文件。
//
// 内容通过 stdin 原始字节流传给远端，而不是拼进命令行：
//   - 命令行长度有上限，大文件必然超限；
//   - 拼进命令行要做 shell 转义，base64 之类的方案会额外膨胀 33%；
//   - 原始字节流不改变文件内容，脚本文件不会被破坏。
func WriteHandler(ctx context.Context, rt *Runtime, in contracts.WriteInput) (contracts.WriteOutput, error) {
	out := contracts.WriteOutput{}

	if in.Path == "" {
		return failWrite(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"path 不能为空", "传入要写入的远端文件路径"))
	}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failWrite(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failWrite(out, err)
	}
	defer unlock()

	// 写前先确认目标类型：目录不能当文件写。
	if in.MakeDirs {
		parent := parentDir(in.Path)
		if parent != "" && parent != "." {
			mkScript := fmt.Sprintf("mkdir -p %s 2>&1", shellQuote(parent))
			mkRes, err := execOnRemote(ctx, sess, rt.Config, mkScript, defaultFileToolTimeout, false, 4096)
			if err != nil {
				return failWrite(out, wrapExecError(err, sess))
			}
			if mkRes.RC != 0 {
				return failWrite(out, remoteError("创建父目录", parent, mkRes.RC, mkRes.Stderr))
			}
		}
	}

	checkScript := fmt.Sprintf(`if [ -d %s ]; then echo DIR; elif [ -e %s ]; then echo FILE; else echo MISSING; fi`,
		shellQuote(in.Path), shellQuote(in.Path))
	check, err := execOnRemote(ctx, sess, rt.Config, checkScript, defaultFileToolTimeout, false, 256)
	if err != nil {
		return failWrite(out, wrapExecError(err, sess))
	}
	switch strings.TrimSpace(check.Stdout) {
	case "DIR":
		return failWrite(out, mcperrors.New(mcperrors.CodeIsDir,
			fmt.Sprintf("%s 是目录", in.Path),
			"用 ssh_mkdir 创建目录，或换一个文件路径"))
	case "FILE":
		// 已有文件直接覆盖/追加，不生成 .bak：
		// 备份文件会污染 ssh_sync 镜像，且用户没有要求保留历史版本。
	}

	// 远端用 cat 接收 stdin：覆盖写用 >，追加写用 >>。
	redirect := ">"
	if in.Append {
		redirect = ">>"
	}
	script := fmt.Sprintf("cat %s %s", redirect, shellQuote(in.Path))

	res, err := execWithInput(ctx, sess, rt.Config, script, strings.NewReader(in.Content), defaultFileToolTimeout, false)
	if err != nil {
		return failWrite(out, wrapExecError(err, sess))
	}
	if res.TimedOut {
		return failWrite(out, mcperrors.New(mcperrors.CodeExecTimeout,
			"写入远端文件超时", "减小文件内容，或调大 timeoutMs"))
	}
	if res.RC != 0 {
		return failWrite(out, remoteError("写入", in.Path, res.RC, res.Stderr))
	}

	out.OK = true
	out.Session = sess.ID()
	out.Path = in.Path
	out.Bytes = len(in.Content)
	return out, nil
}

// parentDir 返回路径的父目录。
//
// 只做字符串处理，不碰文件系统：远端可能没有对应的本地路径语义。
// 相对文件名（无 /）返回 ""，调用方据此跳过建父目录；
// 根目录下的文件（/f）返回 "/"，本身已存在，也无需创建。
func parentDir(path string) string {
	idx := strings.LastIndex(path, "/")
	if idx < 0 {
		return ""
	}
	if idx == 0 {
		return "/"
	}
	return path[:idx]
}

// failWrite 填充错误字段并返回错误。
func failWrite(out contracts.WriteOutput, err error) (contracts.WriteOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}

// ---------------------------------------------------------------------------
// ssh_mkdir
// ---------------------------------------------------------------------------

// MkdirHandler 实现 ssh_mkdir：创建远端目录。
func MkdirHandler(ctx context.Context, rt *Runtime, in contracts.MkdirInput) (contracts.MkdirOutput, error) {
	out := contracts.MkdirOutput{}

	if in.Path == "" {
		return failMkdir(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"path 不能为空", "传入要创建的远端目录路径"))
	}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failMkdir(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failMkdir(out, err)
	}
	defer unlock()

	// 先判断是否已存在：已存在时不算错误，但也不新建。
	checkScript := fmt.Sprintf("if [ -d %s ]; then echo EXISTS; elif [ -e %s ]; then echo FILE; else echo MISSING; fi",
		shellQuote(in.Path), shellQuote(in.Path))
	check, err := execOnRemote(ctx, sess, rt.Config, checkScript, defaultFileToolTimeout, false, 256)
	if err != nil {
		return failMkdir(out, wrapExecError(err, sess))
	}
	switch strings.TrimSpace(check.Stdout) {
	case "EXISTS":
		out.OK = true
		out.Session = sess.ID()
		out.Path = in.Path
		out.Created = false
		return out, nil
	case "FILE":
		return failMkdir(out, mcperrors.New(mcperrors.CodeFileExists,
			fmt.Sprintf("%s 已存在且不是目录", in.Path),
			"换一个路径，或先用 ssh_delete 删掉它"))
	}

	// parents=true 递归创建；false 只创建最后一级，父目录缺失时报错。
	flag := ""
	if in.Parents {
		flag = "-p "
	}
	script := fmt.Sprintf("mkdir %s%s", flag, shellQuote(in.Path))

	res, err := execOnRemote(ctx, sess, rt.Config, script, defaultFileToolTimeout, false, 4096)
	if err != nil {
		return failMkdir(out, wrapExecError(err, sess))
	}
	if res.RC != 0 {
		return failMkdir(out, remoteError("创建目录", in.Path, res.RC, res.Stderr))
	}

	out.OK = true
	out.Session = sess.ID()
	out.Path = in.Path
	out.Created = true
	return out, nil
}

// failMkdir 填充错误字段并返回错误。
func failMkdir(out contracts.MkdirOutput, err error) (contracts.MkdirOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}

// ---------------------------------------------------------------------------
// ssh_delete
// ---------------------------------------------------------------------------

// DeleteHandler 实现 ssh_delete：删除远端文件或目录。
//
// 安全约束：
//   - 删目录必须显式传 recurse=true，否则只删空目录；
//   - 路径不允许是根目录或 home 目录，避免误删整机。
func DeleteHandler(ctx context.Context, rt *Runtime, in contracts.DeleteInput) (contracts.DeleteOutput, error) {
	out := contracts.DeleteOutput{}

	if in.Path == "" {
		return failDelete(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"path 不能为空", "传入要删除的远端文件或目录"))
	}
	if in.Path == "/" || in.Path == "~" {
		return failDelete(out, mcperrors.New(mcperrors.CodePathNotAllowed,
			fmt.Sprintf("拒绝删除 %s", in.Path),
			"只能删除具体的文件或子目录"))
	}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failDelete(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failDelete(out, err)
	}
	defer unlock()

	checkScript := fmt.Sprintf(`if [ -d %s ]; then echo DIR; elif [ -e %s ]; then echo FILE; else echo MISSING; fi`,
		shellQuote(in.Path), shellQuote(in.Path))
	check, err := execOnRemote(ctx, sess, rt.Config, checkScript, defaultFileToolTimeout, false, 256)
	if err != nil {
		return failDelete(out, wrapExecError(err, sess))
	}
	switch strings.TrimSpace(check.Stdout) {
	case "MISSING":
		if in.Force {
			out.OK = true
			out.Session = sess.ID()
			out.Path = in.Path
			out.Deleted = false
			return out, nil
		}
		return failDelete(out, mcperrors.New(mcperrors.CodeFileNotFound,
			fmt.Sprintf("路径不存在：%s", in.Path),
			"确认路径拼写，或传 force=true 忽略不存在"))
	case "DIR":
		if !in.Recurse {
			// 不递归时只允许删空目录，避免误删整棵目录树。
			script := fmt.Sprintf("rmdir %s", shellQuote(in.Path))
			res, err := execOnRemote(ctx, sess, rt.Config, script, defaultFileToolTimeout, false, 4096)
			if err != nil {
				return failDelete(out, wrapExecError(err, sess))
			}
			if res.RC != 0 {
				return failDelete(out, mcperrors.New(mcperrors.CodeSyncFailed,
					fmt.Sprintf("目录 %s 非空，未删除", in.Path),
					"传 recurse=true 递归删除整个目录").WithDetail(trimTail(res.Stderr)))
			}
			out.OK = true
			out.Session = sess.ID()
			out.Path = in.Path
			out.Deleted = true
			return out, nil
		}
	}

	// recurse 与 force 是两个独立开关：
	//   - recurse=true  → 加 -r，允许删目录树；
	//   - force=true    → 加 -f，路径不存在时不报错。
	// 不能用 in.Force 推导 -r，否则 force=true 删单个文件也会变成递归删除。
	flag := ""
	if in.Recurse {
		flag += "r"
	}
	if in.Force {
		flag += "f"
	}
	if flag != "" {
		flag = "-" + flag + " "
	}
	script := fmt.Sprintf("rm %s%s", flag, shellQuote(in.Path))

	res, err := execOnRemote(ctx, sess, rt.Config, script, defaultFileToolTimeout, false, 4096)
	if err != nil {
		return failDelete(out, wrapExecError(err, sess))
	}
	if res.RC != 0 {
		return failDelete(out, remoteError("删除", in.Path, res.RC, res.Stderr))
	}

	out.OK = true
	out.Session = sess.ID()
	out.Path = in.Path
	out.Deleted = true
	return out, nil
}

// failDelete 填充错误字段并返回错误。
func failDelete(out contracts.DeleteOutput, err error) (contracts.DeleteOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}

// ---------------------------------------------------------------------------
// ssh_move
// ---------------------------------------------------------------------------

// MoveHandler 实现 ssh_move：移动或重命名远端路径。
func MoveHandler(ctx context.Context, rt *Runtime, in contracts.MoveInput) (contracts.MoveOutput, error) {
	out := contracts.MoveOutput{}

	if in.Source == "" || in.Dest == "" {
		return failMove(out, mcperrors.New(mcperrors.CodeInvalidArg,
			"source 与 dest 都不能为空", "同时传入源路径与目标路径"))
	}
	if in.Source == "/" {
		return failMove(out, mcperrors.New(mcperrors.CodePathNotAllowed,
			"拒绝移动根目录", "只能移动具体的文件或目录"))
	}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failMove(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failMove(out, err)
	}
	defer unlock()

	checkScript := fmt.Sprintf("if [ -e %s ]; then echo EXISTS; else echo MISSING; fi",
		shellQuote(in.Source))
	check, err := execOnRemote(ctx, sess, rt.Config, checkScript, defaultFileToolTimeout, false, 256)
	if err != nil {
		return failMove(out, wrapExecError(err, sess))
	}
	if strings.TrimSpace(check.Stdout) == "MISSING" {
		return failMove(out, mcperrors.New(mcperrors.CodeFileNotFound,
			fmt.Sprintf("源路径不存在：%s", in.Source),
			"确认路径拼写，或用 ssh_ls 查看目录内容"))
	}

	// 目标已存在时：默认拒绝，避免静默覆盖；overwrite=true 时先删掉目标。
	destCheckScript := fmt.Sprintf("if [ -e %s ]; then echo EXISTS; else echo MISSING; fi",
		shellQuote(in.Dest))
	destCheck, err := execOnRemote(ctx, sess, rt.Config, destCheckScript, defaultFileToolTimeout, false, 256)
	if err != nil {
		return failMove(out, wrapExecError(err, sess))
	}
	if strings.TrimSpace(destCheck.Stdout) == "EXISTS" {
		if !in.Overwrite {
			return failMove(out, mcperrors.New(mcperrors.CodeFileExists,
				fmt.Sprintf("目标已存在：%s", in.Dest),
				"传 overwrite=true 覆盖，或换一个 dest"))
		}
		// 按目标实际类型删除：
		//   - 目标是目录 → rm -r（含内容）；
		//   - 目标是文件/符号链接 → rm -f，不加 -r。
		// 直接 rm -rf 会误伤符号链接指向的目录树之外的语义，且掩盖类型错误。
		destTypeScript := fmt.Sprintf("if [ -d %s ] && [ ! -L %s ]; then echo DIR; else echo FILE; fi",
			shellQuote(in.Dest), shellQuote(in.Dest))
		typeRes, err := execOnRemote(ctx, sess, rt.Config, destTypeScript, defaultFileToolTimeout, false, 256)
		if err != nil {
			return failMove(out, wrapExecError(err, sess))
		}
		rmFlag := "-f"
		if strings.TrimSpace(typeRes.Stdout) == "DIR" {
			rmFlag = "-rf"
		}
		rmScript := fmt.Sprintf("rm %s %s", rmFlag, shellQuote(in.Dest))
		rmRes, err := execOnRemote(ctx, sess, rt.Config, rmScript, defaultFileToolTimeout, false, 4096)
		if err != nil {
			return failMove(out, wrapExecError(err, sess))
		}
		if rmRes.RC != 0 {
			return failMove(out, remoteError("覆盖目标", in.Dest, rmRes.RC, rmRes.Stderr))
		}
	}

	script := fmt.Sprintf("mv %s %s", shellQuote(in.Source), shellQuote(in.Dest))

	res, err := execOnRemote(ctx, sess, rt.Config, script, defaultFileToolTimeout, false, 4096)
	if err != nil {
		return failMove(out, wrapExecError(err, sess))
	}
	if res.RC != 0 {
		return failMove(out, remoteError("移动", in.Source, res.RC, res.Stderr))
	}

	out.OK = true
	out.Session = sess.ID()
	out.Source = in.Source
	out.Dest = in.Dest
	out.Moved = true
	return out, nil
}

// failMove 填充错误字段并返回错误。
func failMove(out contracts.MoveOutput, err error) (contracts.MoveOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
