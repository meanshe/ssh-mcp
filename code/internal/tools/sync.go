package tools

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/mcperrors"
	"github.com/meanshe/ssh-mcp/internal/session"
)

// ---------------------------------------------------------------------------
// ssh_sync：远端 → 本地镜像
// ---------------------------------------------------------------------------

// SyncHandler 实现 ssh_sync：把远端目录同步到本地镜像。
//
// 流程：
//  1. 解析远端根目录与要同步的路径列表；
//  2. 远端 find 列出候选文件（含大小），本地按 exclude 过滤；
//  3. 汇总体积，超过上限则整体拒绝，不做部分传输；
//  4. 逐个文件用 stdin 流下载，写入本地镜像；
//  5. delete=true 时删除镜像中远端已不存在的文件；默认不删。
//
// 之所以先列清单再逐文件传，而不是直接 tar 流：
// tar 流无法在传输前判断总体积，超限时只能传到一半才发现；
// 而本项目要求"体积超限拒绝"，必须先有完整清单。
func SyncHandler(ctx context.Context, rt *Runtime, in contracts.SyncInput) (contracts.SyncOutput, error) {
	out := contracts.SyncOutput{Files: []contracts.SyncFileReport{}}

	localRoot, err := resolveLocalRoot(rt)
	if err != nil {
		return failSync(out, err)
	}
	localDir, err := resolveLocalDir(localRoot, in.Local)
	if err != nil {
		return failSync(out, err)
	}

	sess, err := resolveSession(ctx, rt, in.Session)
	if err != nil {
		return failSync(out, err)
	}
	unlock, err := lockSession(sess)
	if err != nil {
		return failSync(out, err)
	}
	defer unlock()

	remoteRoot := sess.Cwd()
	if remoteRoot == "" {
		remoteRoot = "~"
	}

	excludes := mergeExcludes(rt.Config.SyncExclude, in.Exclude)

	// 远端清单：每行 "size|path"，路径相对远端根目录。
	manifest, err := listRemoteFiles(ctx, sess, rt.Config, remoteRoot, in.Paths)
	if err != nil {
		return failSync(out, err)
	}

	// 本地过滤：排除模式 + 体积预检。
	type candidate struct {
		relPath    string
		absPath    string
		remotePath string
		size       int64
	}
	var candidates []candidate
	var total int64
	maxBytes := in.MaxBytes
	if maxBytes <= 0 {
		maxBytes = rt.Config.MaxSyncBytes
	}

	for _, item := range manifest {
		rel := item.relPath
		if matchAnyExclude(excludes, rel) {
			continue
		}
		total += item.size
		if maxBytes > 0 && total > maxBytes {
			out.Truncated = true
			out.TotalBytes = total
			return failSync(out, mcperrors.New(mcperrors.CodeSizeExceeded,
				fmt.Sprintf("同步体积超过上限：预计 %d 字节，上限 %d 字节", total, maxBytes),
				"用 paths 缩小范围，或调大 SSH_MCP_MAX_SYNC_BYTES").WithDetail(
				fmt.Sprintf("已扫描 %d 个文件", len(candidates))))
		}
		remotePath := remotePathForManifest(item, remoteRoot)
		candidates = append(candidates, candidate{
			relPath:    rel,
			absPath:    filepath.Join(localDir, filepath.FromSlash(rel)),
			remotePath: remotePath,
			size:       item.size,
		})
	}

	// 逐文件下载。
	for _, c := range candidates {
		report := contracts.SyncFileReport{
			Path:   c.relPath,
			Size:   c.size,
			Action: "copied",
		}

		if err := os.MkdirAll(filepath.Dir(c.absPath), 0o755); err != nil {
			report.Action = "failed"
			report.Error = err.Error()
			out.Failed++
			out.Files = append(out.Files, report)
			continue
		}

		if err := downloadRemoteFile(ctx, sess, rt.Config, c.remotePath, c.absPath, c.size); err != nil {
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

	// 镜像独有文件：默认保留，delete=true 才删。
	if in.Delete {
		remoteSet := make(map[string]bool, len(candidates))
		for _, c := range candidates {
			remoteSet[c.relPath] = true
		}
		if err := deleteLocalOrphans(localDir, remoteSet, excludes); err != nil {
			return failSync(out, err)
		}
	}

	out.OK = out.Failed == 0
	out.Session = sess.ID()
	out.Local = localDir
	if !out.OK {
		e := mcperrors.New(mcperrors.CodeSyncFailed,
			fmt.Sprintf("同步完成但有 %d 个文件失败", out.Failed),
			"查看 files 数组中 action=failed 的条目")
		out.Code = string(e.Code)
		out.Message = e.Message
		out.Hint = e.Hint
		return out, e
	}
	return out, nil
}

// remoteFile 是远端清单里的一个文件。
type remoteFile struct {
	relPath    string // 相对镜像根的路径
	remotePath string // 远端实际路径；绝对路径不拼 cwd
	absolute   bool   // 源路径是否为绝对路径
	size       int64
}

// listRemoteFiles 列出远端待同步文件。
//
// paths 为空时同步整个远端根目录；否则只同步列出的子路径。
// 每条清单项形如 "size|relpath"。
func listRemoteFiles(
	ctx context.Context,
	sess *session.Session,
	cfg *config.Config,
	remoteRoot string,
	paths []string,
) ([]remoteFile, error) {
	roots := paths
	if len(roots) == 0 {
		roots = []string{"."}
	}

	// 一次 find 覆盖所有根，输出 "size|relpath"。
	// relpath 相对 remoteRoot，保证本地镜像目录结构与远端一致。
	quoted := make([]string, 0, len(roots))
	for _, r := range roots {
		quoted = append(quoted, quoteCwd(r))
	}

	script := fmt.Sprintf(`for base in %s; do
  [ -e "$base" ] || continue
  if [ -d "$base" ]; then
    find "$base" -type f -exec sh -c '
for p do
  sz=$(stat -c %%s "$p" 2>/dev/null || echo 0)
  printf "%%s|%%s\n" "$sz" "$p"
done
' sh {} + 2>/dev/null
  else
    sz=$(stat -c %%s "$base" 2>/dev/null || echo 0)
    printf "%%s|%%s\n" "$sz" "$base"
  fi
done`, strings.Join(quoted, " "))

	res, err := execOnRemote(ctx, sess, cfg, script, defaultFileToolTimeout, false, 4*1024*1024)
	if err != nil {
		return nil, wrapExecError(err, sess)
	}
	if res.TimedOut {
		return nil, mcperrors.New(mcperrors.CodeExecTimeout,
			"列举远端文件超时", "缩小 paths 范围，或分批同步")
	}
	if res.RC != 0 {
		return nil, remoteError("列举远端文件", remoteRoot, res.RC, res.Stderr)
	}

	var out []remoteFile
	seen := make(map[string]bool)
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 2)
		if len(parts) < 2 {
			continue
		}
		var size int64
		fmt.Sscanf(parts[0], "%d", &size)
		raw := strings.TrimSpace(parts[1])
		absolute := strings.HasPrefix(raw, "/")
		rel := normalizeRel(raw)
		if rel == "" || seen[rel] {
			continue
		}
		seen[rel] = true
		// 绝对路径去掉开头的 / 作为镜像内相对路径，避免 filepath.Join 拼接时
		// 把 /etc/hosts 写到镜像根目录下的 etc/hosts 之外的位置。
		out = append(out, remoteFile{
			relPath:    rel,
			remotePath: raw,
			absolute:   absolute,
			size:       size,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].relPath < out[j].relPath })
	return out, nil
}

// normalizeRel 归一化远端相对路径：去前缀 "./"、统一分隔符。
func normalizeRel(p string) string {
	p = strings.TrimSpace(p)
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	if p == "." {
		return ""
	}
	return path.Clean(p)
}

// remotePathForManifest 把清单条目还原成远端可访问的真实路径。
// 绝对路径用原始路径（含开头 '/'）；相对路径以会话 cwd 为根拼接。
// 历史缺陷：曾用 relPath 作绝对值初值，normalizeRel 已剥掉开头 '/'，
// 导致远端 cat 收到相对路径而报"没有那个文件或目录"。
func remotePathForManifest(item remoteFile, remoteRoot string) string {
	if item.absolute {
		return item.remotePath
	}
	return joinRemote(remoteRoot, item.relPath)
}

// joinRemote 把远端根目录与相对路径拼起来。
func joinRemote(root, rel string) string {
	if rel == "" {
		return root
	}
	if root == "" || root == "~" {
		return rel
	}
	return strings.TrimSuffix(root, "/") + "/" + rel
}

// downloadRemoteFile 把远端文件下载到本地路径。
//
// 远端用 cat 输出内容，本地捕获 stdout 后落盘。
// 输出上限按文件实际大小给：超限会被传输层截断，此时视为失败，
// 不能把半截文件当成完整内容写进镜像。
func downloadRemoteFile(
	ctx context.Context,
	sess *session.Session,
	cfg *config.Config,
	remotePath, localPath string,
	size int64,
) error {
	script := fmt.Sprintf("cat %s", quoteCwd(remotePath))

	// 上限：文件大小 + 64 KiB 余量，余量用于容忍 stat 精度误差。
	limit := int(size) + 64*1024
	if limit < 64*1024 {
		limit = 64 * 1024
	}

	res, err := execOnRemote(ctx, sess, cfg, script, defaultFileToolTimeout, false, limit)
	if err != nil {
		return err
	}
	if res.TimedOut {
		return fmt.Errorf("下载超时: %s", remotePath)
	}
	if res.RC != 0 {
		return fmt.Errorf("下载失败 %s: %s", remotePath, trimTail(res.Stderr))
	}
	if res.Truncated {
		return fmt.Errorf("下载被截断，文件过大: %s", remotePath)
	}

	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return err
	}
	// 先写临时文件再原子改名：中途失败不会留下半截文件被误认为完整内容。
	tmpPath := localPath + ".ssh-mcp-tmp"
	if err := os.WriteFile(tmpPath, []byte(res.Stdout), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, localPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// deleteLocalOrphans 删除镜像中远端已不存在的文件。
//
// 递归处理每一层：远端只有 a/b/c.txt 时，本地 a/orphan.txt 必须被删掉，
// 不能因为目录 a 整体"有远端文件"就跳过整个子树。
//
// 保护规则：
//   - 命中 exclude 的文件/目录一律保留；
//   - 远端仍存在的文件保留；
//   - 目录递归清理后若为空则一并删除。
func deleteLocalOrphans(localDir string, remoteSet map[string]bool, excludes []string) error {
	return pruneLocalDir(localDir, "", remoteSet, excludes)
}

// pruneLocalDir 递归清理单个镜像目录。relDir 是该目录相对镜像根的路径。
func pruneLocalDir(dir, relDir string, remoteSet map[string]bool, excludes []string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		full := filepath.Join(dir, e.Name())
		rel := e.Name()
		if relDir != "" {
			rel = relDir + "/" + rel
		}

		if e.IsDir() {
			if matchAnyExclude(excludes, rel) {
				continue
			}
			if err := pruneLocalDir(full, rel, remoteSet, excludes); err != nil {
				return err
			}
			// 递归后为空目录说明远端已无对应内容，删掉它。
			remaining, err := os.ReadDir(full)
			if err != nil {
				return err
			}
			if len(remaining) == 0 {
				if err := os.Remove(full); err != nil {
					return err
				}
			}
			continue
		}

		if remoteSet[rel] || matchAnyExclude(excludes, rel) {
			continue
		}
		if err := os.Remove(full); err != nil {
			return err
		}
	}
	return nil
}

// mergeExcludes 合并配置默认排除模式与本次调用额外排除的模式。
func mergeExcludes(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	seen := make(map[string]bool)
	for _, list := range [][]string{base, extra} {
		for _, p := range list {
			p = strings.TrimSpace(p)
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// matchAnyExclude 判断路径是否命中任一排除模式。
func matchAnyExclude(excludes []string, relPath string) bool {
	for _, p := range excludes {
		if matchExclude(p, relPath) {
			return true
		}
	}
	return false
}

// resolveLocalRoot 返回本地镜像根目录。
func resolveLocalRoot(rt *Runtime) (string, error) {
	root := rt.Config.LocalRoot
	if root == "" {
		return "", mcperrors.New(mcperrors.CodeInternal,
			"本地镜像根目录未配置", "设置 SSH_MCP_LOCAL_ROOT 环境变量")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", mcperrors.New(mcperrors.CodeInternal,
			"解析本地镜像根目录失败", "检查 SSH_MCP_LOCAL_ROOT 的取值").WithDetail(err.Error())
	}
	return abs, nil
}

// resolveLocalDir 把请求的本地目录解析到镜像根目录内。
//
// 解析规则：
//   - requested 为空 → 镜像根目录；
//   - requested 是相对路径 → 相对【镜像根目录】解析，而不是进程 CWD；
//   - requested 是绝对路径 → 原样使用。
//
// 越界检查分两层：
//  1. 词法检查：filepath.Rel 结果不能以 ".." 开头；
//  2. 符号链接检查：对已存在的路径做 EvalSymlinks，真实路径仍须在
//     镜像根目录内——否则 root/link → /etc 这类符号链接能绕过词法检查，
//     把文件写到镜像之外。
func resolveLocalDir(root, requested string) (string, error) {
	target := root
	if requested != "" {
		if filepath.IsAbs(requested) {
			target = filepath.Clean(requested)
		} else {
			// 相对路径以镜像根为基准，避免进程 CWD 影响同步落点。
			target = filepath.Join(root, requested)
		}
	}

	// 先把 root 本身解析成真实路径，作为两层检查的统一基准。
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", mcperrors.New(mcperrors.CodeInternal,
				"解析镜像根目录失败", "检查 SSH_MCP_LOCAL_ROOT").WithDetail(err.Error())
		}
		realRoot = root
	}

	rel, err := filepath.Rel(realRoot, target)
	if err != nil {
		return "", mcperrors.New(mcperrors.CodePathNotAllowed,
			"本地目录不在镜像根目录内", "使用镜像根目录或其子目录").WithDetail(err.Error())
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", mcperrors.New(mcperrors.CodePathNotAllowed,
			fmt.Sprintf("本地目录 %s 超出镜像根目录 %s", target, root),
			"只能使用镜像根目录内的路径")
	}

	if err := os.MkdirAll(target, 0o755); err != nil {
		return "", mcperrors.New(mcperrors.CodeInternal,
			"创建本地镜像目录失败", "检查目录权限").WithDetail(err.Error())
	}

	// 创建完成后再解析符号链接；存在 link → /etc 时此处会被拦下。
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", mcperrors.New(mcperrors.CodeInternal,
			"解析本地镜像目录失败", "检查路径是否为有效符号链接").WithDetail(err.Error())
	}
	relReal, err := filepath.Rel(realRoot, realTarget)
	if err != nil || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) {
		return "", mcperrors.New(mcperrors.CodePathNotAllowed,
			fmt.Sprintf("本地目录 %s 通过符号链接指向镜像根目录之外", target),
			"使用镜像根目录内的真实目录")
	}
	return target, nil
}

// failSync 填充错误字段并返回错误。
func failSync(out contracts.SyncOutput, err error) (contracts.SyncOutput, error) {
	e := mcperrors.From(err)
	out.OK = false
	out.Code = string(e.Code)
	out.Message = e.Message
	out.Hint = e.Hint
	return out, e
}
