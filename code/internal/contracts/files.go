// Package contracts 文件操作与镜像同步工具的输入输出契约。
//
// 与 types.go 同属 contracts 包：本包只放 struct 定义与 json/jsonschema tag，
// 不含业务逻辑，也不 import MCP SDK。
package contracts

// ---------------------------------------------------------------------------
// ssh_ls
// ---------------------------------------------------------------------------

// LsInput 是 ssh_ls 的入参。
type LsInput struct {
	Session    string `json:"session" jsonschema:"会话 id 或名称，必填"`
	Path       string `json:"path,omitempty" jsonschema:"要列出的远端目录，默认会话当前目录"`
	All        bool   `json:"all,omitempty" jsonschema:"是否包含以点开头的隐藏项"`
	Recursive  bool   `json:"recursive,omitempty" jsonschema:"是否递归列出子目录"`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"最多返回条目数，默认 500"`
}

// LsEntry 是一个远端目录条目。
type LsEntry struct {
	Name  string `json:"name" jsonschema:"条目名"`
	Path  string `json:"path" jsonschema:"完整远端路径"`
	Size  int64  `json:"size" jsonschema:"字节大小；目录为 0"`
	Mode  string `json:"mode" jsonschema:"权限位，如 0755"`
	IsDir bool   `json:"is_dir" jsonschema:"是否为目录"`
}

// LsOutput 是 ssh_ls 的出参。
type LsOutput struct {
	OK        bool      `json:"ok" jsonschema:"查询是否成功"`
	Session   string    `json:"session" jsonschema:"会话 id"`
	Path      string    `json:"path" jsonschema:"被列出的远端目录"`
	Entries   []LsEntry `json:"entries" jsonschema:"目录条目列表"`
	Total     int       `json:"total" jsonschema:"实际返回条目数"`
	Truncated bool      `json:"truncated" jsonschema:"是否因超过上限被截断"`
	Code      string    `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message   string    `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint      string    `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_cat
// ---------------------------------------------------------------------------

// CatInput 是 ssh_cat 的入参。
type CatInput struct {
	Session    string `json:"session" jsonschema:"会话 id 或名称，必填"`
	Path       string `json:"path" jsonschema:"要读取的远端文件路径，必填"`
	MaxBytes   int    `json:"max_bytes,omitempty" jsonschema:"最多读取字节数，默认 1048576"`
	LineNumber bool   `json:"line_number,omitempty" jsonschema:"是否给每行加行号前缀"`
}

// CatOutput 是 ssh_cat 的出参。
type CatOutput struct {
	OK        bool   `json:"ok" jsonschema:"读取是否成功"`
	Session   string `json:"session" jsonschema:"会话 id"`
	Path      string `json:"path" jsonschema:"被读取的远端文件路径"`
	Content   string `json:"content" jsonschema:"文件内容"`
	Bytes     int    `json:"bytes" jsonschema:"实际返回字节数"`
	Truncated bool   `json:"truncated" jsonschema:"内容是否因超过上限被截断"`
	Code      string `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message   string `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint      string `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_write
// ---------------------------------------------------------------------------

// WriteInput 是 ssh_write 的入参。
type WriteInput struct {
	Session  string `json:"session" jsonschema:"会话 id 或名称，必填"`
	Path     string `json:"path" jsonschema:"要写入的远端文件路径，必填"`
	Content  string `json:"content" jsonschema:"要写入的文件内容"`
	Append   bool   `json:"append,omitempty" jsonschema:"是否追加而非覆盖"`
	MakeDirs bool   `json:"make_dirs,omitempty" jsonschema:"父目录不存在时是否自动创建"`
}

// WriteOutput 是 ssh_write 的出参。
type WriteOutput struct {
	OK      bool   `json:"ok" jsonschema:"写入是否成功"`
	Session string `json:"session" jsonschema:"会话 id"`
	Path    string `json:"path" jsonschema:"被写入的远端文件路径"`
	Bytes   int    `json:"bytes" jsonschema:"实际写入字节数"`
	Code    string `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message string `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint    string `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_grep
// ---------------------------------------------------------------------------

// GrepInput 是 ssh_grep 的入参。
type GrepInput struct {
	Session    string `json:"session" jsonschema:"会话 id 或名称，必填"`
	Pattern    string `json:"pattern" jsonschema:"要搜索的正则表达式，必填"`
	Path       string `json:"path,omitempty" jsonschema:"搜索路径，文件或目录；目录会递归搜索"`
	Fixed      bool   `json:"fixed,omitempty" jsonschema:"按字面量匹配而非正则"`
	IgnoreCase bool   `json:"ignore_case,omitempty" jsonschema:"是否忽略大小写"`
	MaxMatches int    `json:"max_matches,omitempty" jsonschema:"最多返回匹配数，默认 200"`
}

// GrepMatch 是一条匹配记录。
type GrepMatch struct {
	Path string `json:"path" jsonschema:"命中文件路径"`
	Line int    `json:"line" jsonschema:"命中行号，从 1 开始"`
	Text string `json:"text" jsonschema:"命中行内容"`
}

// GrepOutput 是 ssh_grep 的出参。
type GrepOutput struct {
	OK        bool        `json:"ok" jsonschema:"搜索是否成功"`
	Session   string      `json:"session" jsonschema:"会话 id"`
	Pattern   string      `json:"pattern" jsonschema:"实际使用的搜索模式"`
	Matches   []GrepMatch `json:"matches" jsonschema:"匹配记录列表"`
	Total     int         `json:"total" jsonschema:"实际返回匹配数"`
	Truncated bool        `json:"truncated" jsonschema:"是否因超过上限被截断"`
	Code      string      `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message   string      `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint      string      `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_glob
// ---------------------------------------------------------------------------

// GlobInput 是 ssh_glob 的入参。
type GlobInput struct {
	Session    string `json:"session" jsonschema:"会话 id 或名称，必填"`
	Pattern    string `json:"pattern" jsonschema:"匹配模式，如 *.log 或 /var/log 下的 **/*.txt，必填"`
	Path       string `json:"path,omitempty" jsonschema:"搜索根目录，默认会话当前目录"`
	MaxMatches int    `json:"max_matches,omitempty" jsonschema:"最多返回匹配数，默认 200"`
}

// GlobOutput 是 ssh_glob 的出参。
type GlobOutput struct {
	OK        bool     `json:"ok" jsonschema:"查找是否成功"`
	Session   string   `json:"session" jsonschema:"会话 id"`
	Pattern   string   `json:"pattern" jsonschema:"实际使用的匹配模式"`
	Matches   []string `json:"matches" jsonschema:"匹配的远端路径列表"`
	Total     int      `json:"total" jsonschema:"实际返回匹配数"`
	Truncated bool     `json:"truncated" jsonschema:"是否因超过上限被截断"`
	Code      string   `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message   string   `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint      string   `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_mkdir
// ---------------------------------------------------------------------------

// MkdirInput 是 ssh_mkdir 的入参。
type MkdirInput struct {
	Session string `json:"session" jsonschema:"会话 id 或名称，必填"`
	Path    string `json:"path" jsonschema:"要创建的远端目录路径，必填"`
	Parents bool   `json:"parents,omitempty" jsonschema:"是否同时创建缺失的父目录"`
}

// MkdirOutput 是 ssh_mkdir 的出参。
type MkdirOutput struct {
	OK      bool   `json:"ok" jsonschema:"创建是否成功"`
	Session string `json:"session" jsonschema:"会话 id"`
	Path    string `json:"path" jsonschema:"被创建的远端目录路径"`
	Created bool   `json:"created" jsonschema:"是否本次新建；目录已存在时为 false"`
	Code    string `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message string `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint    string `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_delete
// ---------------------------------------------------------------------------

// DeleteInput 是 ssh_delete 的入参。
type DeleteInput struct {
	Session string `json:"session" jsonschema:"会话 id 或名称，必填"`
	Path    string `json:"path" jsonschema:"要删除的远端文件或目录，必填"`
	Recurse bool   `json:"recurse,omitempty" jsonschema:"目录是否递归删除"`
	Force   bool   `json:"force,omitempty" jsonschema:"文件不存在时是否不报错"`
}

// DeleteOutput 是 ssh_delete 的出参。
type DeleteOutput struct {
	OK      bool   `json:"ok" jsonschema:"删除是否成功"`
	Session string `json:"session" jsonschema:"会话 id"`
	Path    string `json:"path" jsonschema:"被删除的远端路径"`
	Deleted bool   `json:"deleted" jsonschema:"是否实际删除了内容"`
	Code    string `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message string `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint    string `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_move
// ---------------------------------------------------------------------------

// MoveInput 是 ssh_move 的入参。
type MoveInput struct {
	Session   string `json:"session" jsonschema:"会话 id 或名称，必填"`
	Source    string `json:"source" jsonschema:"源路径，必填"`
	Dest      string `json:"dest" jsonschema:"目标路径，必填"`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"目标已存在时是否覆盖"`
}

// MoveOutput 是 ssh_move 的出参。
type MoveOutput struct {
	OK      bool   `json:"ok" jsonschema:"移动是否成功"`
	Session string `json:"session" jsonschema:"会话 id"`
	Source  string `json:"source" jsonschema:"源路径"`
	Dest    string `json:"dest" jsonschema:"目标路径"`
	Moved   bool   `json:"moved" jsonschema:"是否实际完成了移动"`
	Code    string `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message string `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint    string `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_sync
// ---------------------------------------------------------------------------

// SyncInput 是 ssh_sync 的入参：把远端目录同步到本地镜像。
type SyncInput struct {
	Session  string   `json:"session" jsonschema:"会话 id 或名称，必填"`
	Paths    []string `json:"paths,omitempty" jsonschema:"要同步的远端路径列表；为空则同步整个远端工作区"`
	Exclude  []string `json:"exclude,omitempty" jsonschema:"额外排除的 glob 模式；与配置默认值合并"`
	Local    string   `json:"local,omitempty" jsonschema:"本地镜像目标目录；必须在本地镜像根目录内，默认取根目录"`
	Delete   bool     `json:"delete,omitempty" jsonschema:"是否删除镜像中远端已不存在的文件；默认不删"`
	MaxBytes int64    `json:"max_bytes,omitempty" jsonschema:"本次传输的最大字节数，默认取配置"`
}

// SyncFileReport 是单个文件的同步结果。
type SyncFileReport struct {
	Path   string `json:"path" jsonschema:"远端路径"`
	Size   int64  `json:"size" jsonschema:"字节大小"`
	Action string `json:"action" jsonschema:"动作：copied / skipped / failed"`
	Error  string `json:"error,omitempty" jsonschema:"失败原因"`
}

// SyncOutput 是 ssh_sync 的出参。
type SyncOutput struct {
	OK         bool             `json:"ok" jsonschema:"同步是否整体成功"`
	Session    string           `json:"session" jsonschema:"会话 id"`
	Local      string           `json:"local" jsonschema:"本地镜像目录"`
	Files      []SyncFileReport `json:"files" jsonschema:"逐文件同步结果"`
	Copied     int              `json:"copied" jsonschema:"成功复制文件数"`
	Skipped    int              `json:"skipped" jsonschema:"跳过文件数"`
	Failed     int              `json:"failed" jsonschema:"失败文件数"`
	TotalBytes int64            `json:"total_bytes" jsonschema:"本次传输的总字节数"`
	Truncated  bool             `json:"truncated" jsonschema:"是否因体积超限被拒绝"`
	Code       string           `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message    string           `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint       string           `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}

// ---------------------------------------------------------------------------
// ssh_push
// ---------------------------------------------------------------------------

// PushInput 是 ssh_push 的入参：把本地镜像回推远端。
type PushInput struct {
	Session  string   `json:"session" jsonschema:"会话 id 或名称，必填"`
	Paths    []string `json:"paths,omitempty" jsonschema:"要回推的本地文件列表；为空则推送整个本地镜像目录"`
	Exclude  []string `json:"exclude,omitempty" jsonschema:"额外排除的 glob 模式；与配置默认值合并"`
	Local    string   `json:"local,omitempty" jsonschema:"本地镜像源目录；必须在本地镜像根目录内，默认取根目录"`
	Remote   string   `json:"remote,omitempty" jsonschema:"远端目标目录，默认取会话当前目录"`
	MaxBytes int64    `json:"max_bytes,omitempty" jsonschema:"本次传输的最大字节数，默认取配置"`
}

// PushFileReport 是单个文件的回推结果。
type PushFileReport struct {
	Path   string `json:"path" jsonschema:"本地路径"`
	Size   int64  `json:"size" jsonschema:"字节大小"`
	Action string `json:"action" jsonschema:"动作：copied / skipped / failed"`
	Error  string `json:"error,omitempty" jsonschema:"失败原因"`
}

// PushOutput 是 ssh_push 的出参。
type PushOutput struct {
	OK         bool             `json:"ok" jsonschema:"回推是否整体成功"`
	Session    string           `json:"session" jsonschema:"会话 id"`
	Remote     string           `json:"remote" jsonschema:"远端目标目录"`
	Files      []PushFileReport `json:"files" jsonschema:"逐文件回推结果"`
	Copied     int              `json:"copied" jsonschema:"成功推送文件数"`
	Skipped    int              `json:"skipped" jsonschema:"跳过文件数"`
	Failed     int              `json:"failed" jsonschema:"失败文件数"`
	TotalBytes int64            `json:"total_bytes" jsonschema:"本次传输的总字节数"`
	Truncated  bool             `json:"truncated" jsonschema:"是否因体积超限被拒绝"`
	Code       string           `json:"code,omitempty" jsonschema:"错误码，成功时为空"`
	Message    string           `json:"message,omitempty" jsonschema:"错误描述，成功时为空"`
	Hint       string           `json:"hint,omitempty" jsonschema:"可操作的修复建议，成功时为空"`
}
