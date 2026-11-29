// Package mcperrors 定义本项目全部业务错误码与错误类型。
//
// 包名刻意不叫 errors：与标准库 errors 同名会导致 import 歧义
// （errors.New 与 errors.Error 并存时无法同时引用）。
package mcperrors

import (
	"errors"
	"strings"
)

// Code 是本项目全部业务错误码。
type Code string

const (
	CodeInvalidArg         Code = "INVALID_ARG"
	CodeSessionNotFound    Code = "SESSION_NOT_FOUND"
	CodeSessionClosed      Code = "SESSION_CLOSED"
	CodeSessionDead        Code = "SESSION_DEAD"
	CodeSessionExists      Code = "SESSION_EXISTS"
	CodeSessionBusy        Code = "SESSION_BUSY"
	CodeSessionLimit       Code = "SESSION_LIMIT"
	CodeConnectTimeout     Code = "CONNECT_TIMEOUT"
	CodeAuthFailed         Code = "AUTH_FAILED"
	CodeHostKeyRejected    Code = "HOST_KEY_REJECTED"
	CodeHostKeyUnsupported Code = "HOST_KEY_UNSUPPORTED"
	CodeConnectionRefused  Code = "CONNECTION_REFUSED"
	CodeDNSFailure         Code = "DNS_FAILURE"
	CodeExecTimeout        Code = "EXEC_TIMEOUT"
	CodeCwdUnavailable     Code = "CWD_UNAVAILABLE"
	CodeTransportLost      Code = "TRANSPORT_LOST"
	CodeKeygenFailed       Code = "KEYGEN_FAILED"
	CodeInstallFailed      Code = "INSTALL_FAILED"
	CodeInternal           Code = "INTERNAL"

	// 文件与同步相关错误码。
	CodeFileNotFound   Code = "FILE_NOT_FOUND"
	CodeFileExists     Code = "FILE_EXISTS"
	CodeFileNotDir     Code = "FILE_NOT_DIR"
	CodeIsDir          Code = "IS_DIR"
	CodePathNotAllowed Code = "PATH_NOT_ALLOWED"
	CodeSizeExceeded   Code = "SIZE_EXCEEDED"
	CodeSyncFailed     Code = "SYNC_FAILED"
)

// maxDetailLen 限制底层原文长度，避免把巨量日志灌进 MCP 返回值。
const maxDetailLen = 512

// Error 是业务错误：带码、带可操作提示、带底层原文。
type Error struct {
	Code    Code
	Message string
	Hint    string
	Detail  string // 底层原文，截断 512 字节
	Session string
}

// New 构造业务错误。
func New(code Code, message, hint string) *Error {
	return &Error{Code: code, Message: message, Hint: hint}
}

// WithDetail 附加底层原文（自动截断）。
func (e *Error) WithDetail(detail string) *Error {
	e.Detail = truncate(detail, maxDetailLen)
	return e
}

// WithSession 附加会话名。
func (e *Error) WithSession(s string) *Error {
	e.Session = s
	return e
}

// Error 文本的三要素格式：code / message / hint / detail。
// 这是错误信息的唯一渲染出口，保证 Agent 在文本块里就能拿到可操作信息。
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(string(e.Code))
	b.WriteString(": ")
	b.WriteString(e.Message)
	if e.Hint != "" {
		b.WriteString("\n提示：")
		b.WriteString(e.Hint)
	}
	if e.Detail != "" {
		b.WriteString("\n原始错误：")
		b.WriteString(e.Detail)
	}
	if e.Session != "" {
		b.WriteString("\n会话：")
		b.WriteString(e.Session)
	}
	return b.String()
}

// As 提取 *Error，便于 errors.As 使用。
func (e *Error) As(target any) bool {
	t, ok := target.(**Error)
	if !ok {
		return false
	}
	*t = e
	return true
}

// As 是 errors.As 的薄封装，提取 *Error。
func As(err error, target **Error) bool {
	if err == nil {
		return false
	}
	return errors.As(err, target)
}

// Is 支持 errors.Is(err, CodeXxx) 的码级比较。
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok {
		return false
	}
	return t.Code == e.Code
}

// From 把任意 error 归一化为 *Error。
// 已是 *Error 的原样返回；否则包成 INTERNAL 并保留原文。
func From(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return New(CodeInternal, "内部错误", "查看服务端 stderr 日志获取细节").WithDetail(err.Error())
}

// truncate 按字节截断字符串，必要时补省略标记。
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…(truncated)"
}
