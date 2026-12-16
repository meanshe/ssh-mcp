package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
)

// ---------------------------------------------------------------------------
// ssh_push：本地镜像 → 远端
// ---------------------------------------------------------------------------

// PushHandler 实现 ssh_push：把本地镜像推回远端。
//
// 与 ssh_sync 的方向相反，但安全约束更严：
//   - 自动排除 .remote-ssh.json（插件自己的工作区标记）与占位 README.md；
//     这两者是元数据，不该出现在目标机上。
//   - 只推送镜像根目录内的文件，绝不越界读取本地任意路径。
//   - 体积超限整体拒绝。
func PushHandler(ctx context.Context, rt *Runtime, in contracts.PushInput) (contracts.PushOutput, error) {
	out := contracts.PushOutput{Files: []contracts.PushFileReport{}}

	localRoot, err := resolveLocalRoot(rt)
	if err != nil {
		return failPush(out, err)
	}
	localDir, err := resolveLocalDir(localRoot, in.Local)
	if err != nil {
		return failPush(out, err)
	}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failPush(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failPush(out, err)
	}
	defer unlock()

	remoteRoot := in.Remote
	if remoteRoot == "" {
		remoteRoot = sess.Cwd()
	}
	if remoteRoot == "" {
		remoteRoot = "~"
	}

	// push 固有的排除项：插件工作区标记与占位说明文件。
	// 这两者只属于本地镜像，不能推到目标机。
	pushExcludes := append([]string{".remote-ssh.json", "README.md"}, rt.Config.SyncExclude...)
	excludes := mergeExcludes(pushExcludes, in.Exclude)

	// 本地候选文件。
	type candidate struct {
		relPath string
		absPath string
		size    int64
	}
	var candidates []candidate
	var total int64
	maxBytes := in.MaxBytes
	if maxBytes <= 0 {
		maxBytes = rt.Config.MaxSyncBytes
	}

	scanErr := filepath.Walk(localDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			return nil
		}
		// 符号链接一律跳过：os.Open 会跟随链接读到镜像根目录之外的内容，
		// 词法上的路径边界检查对此无效。
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		rel, relErr := filepath.Rel(localDir, p)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if matchAnyExclude(excludes, rel) {
			return nil
		}
		// paths 参数收窄范围：只推送列出的相对路径及其子文件。
		if len(in.Paths) > 0 && !matchAnyPath(in.Paths, rel) {
			return nil
		}
		total += info.Size()
		if maxBytes > 0 && total > maxBytes {
			return errPushTooLarge(total, maxBytes)
		}
		candidates = append(candidates, candidate{
			relPath: rel,
			absPath: p,
			size:    info.Size(),
		})
		return nil
	})
	if scanErr != nil {
		e := mcperrors.From(scanErr)
		if e.Code == mcperrors.CodeSizeExceeded {
			out.Truncated = true
			out.TotalBytes = total
			return failPush(out, e)
		}
		return failPush(out, mcperrors.New(mcperrors.CodeInternal,
			"扫描本地镜像失败", "检查目录权限").WithDetail(scanErr.Error()))
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].relPath < candidates[j].relPath })

	// 逐文件上传：内容通过 stdin 原始字节流送入远端。
	for _, c := range candidates {
		report := contracts.PushFileReport{
			Path:   c.relPath,
			Size:   c.size,
			Action: "copied",
		}

		remotePath := joinRemote(remoteRoot, c.relPath)
		if err := uploadLocalFile(ctx, sess, rt.Config, c.absPath, remotePath); err != nil {
			report.Action = "failed"
			report.Error = err.Error()
			out.Failed++
			out.Files = append(out.Files, report)
			continue
		}

		out.Copied++
		out.TotalBytes += c.size
		out.Files = append(out.Files, report)
	}

	out.OK = out.Failed == 0
	out.Session = sess.ID()
	out.Remote = remoteRoot
	if !out.OK {
		e := mcperrors.New(mcperrors.CodeSyncFailed,
			fmt.Sprintf("回推完成但有 %d 个文件失败", out.Failed),
			"查看 files 数组中 action=failed 的条目")
		out.Code = string(e.Code)
		out.Message = e.Message
		out.Hint = e.Hint
		return out, e
	}
	return out, nil
}

// errPushTooLarge 构造体积超限错误。
func errPushTooLarge(total int64, max int64) error {
	return mcperrors.New(mcperrors.CodeSizeExceeded,
		fmt.Sprintf("回推体积超过上限：预计 %d 字节，上限 %d 字节", total, max),
		"用 paths 缩小范围，或调大 SSH_MCP_MAX_SYNC_BYTES")
}

// matchAnyPath 判断相对路径是否落在 paths 列出的任一路径之下。
//
// paths 可以是文件（精确匹配）或目录（前缀匹配）。
func matchAnyPath(paths []string, rel string) bool {
	for _, p := range paths {
		p = filepath.ToSlash(strings.TrimSpace(p))
		p = strings.TrimPrefix(p, "./")
		p = strings.Trim(p, "/")
		if p == "" {
			continue
		}
		if p == rel {
			return true
		}
		if strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

// uploadLocalFile 把本地文件上传到远端。
//
// 远端执行 `cat > 目标路径`，本地把文件内容作为 stdin 送过去。
// 这样内容以原始字节流传输，不受命令长度限制，也不必 base64 转义。
func uploadLocalFile(
	ctx context.Context,
	sess *session.Session,
	cfg *config.Config,
	localPath, remotePath string,
) error {
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()

	// 远端父目录必须先建好，否则 cat 重定向会失败。
	// 相对文件名（无 /）的 parentDir 返回 ""，无需创建。
	if parent := parentDir(remotePath); parent != "" && parent != "/" {
		mkScript := fmt.Sprintf("mkdir -p %s 2>&1", quoteCwd(parent))
		mkRes, err := execOnRemote(ctx, sess, cfg, mkScript, defaultFileToolTimeout, false, 4096)
		if err != nil {
			return err
		}
		if mkRes.RC != 0 {
			return fmt.Errorf("创建远端父目录失败 %s: %s", parent, trimTail(mkRes.Stderr))
		}
	}

	script := fmt.Sprintf("cat > %s", quoteCwd(remotePath))
	// wrap 必须为 false：进程组包装把命令放进后台子 shell，
	// busybox ash / dash 会把后台作业的 stdin 重定向到 /dev/null，
	// 导致远端 cat 读到 EOF、写出 0 字节文件却返回 rc=0（假成功）。
	// 文件上传的内容由 stdin 流式送入，不能被 wrapper 吞掉；
	// 超时取消由 ExecWithInput 的 ctx/timeout 分支负责，无需进程组包装。
	res, err := execWithInput(ctx, sess, cfg, script, f, defaultFileToolTimeout, false)
	if err != nil {
		return err
	}
	if res.TimedOut {
		return fmt.Errorf("上传超时: %s", remotePath)
	}
	if res.RC != 0 {
		return fmt.Errorf("上传失败 %s: %s", remotePath, trimTail(res.Stderr))
	}
	return nil
}

// failPush 填充错误字段并返回错误。
func failPush(out contracts.PushOutput, err error) (contracts.PushOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
