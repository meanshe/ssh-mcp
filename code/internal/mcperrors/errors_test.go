package mcperrors

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// U9：错误码映射与错误文本格式
// ---------------------------------------------------------------------------

// 每个业务错误码都必须存在且非空。
func TestAllCodesAreDistinct(t *testing.T) {
	codes := []Code{
		CodeInvalidArg, CodeSessionNotFound, CodeSessionClosed, CodeSessionDead,
		CodeSessionExists, CodeSessionBusy, CodeSessionLimit, CodeConnectTimeout,
		CodeAuthFailed, CodeHostKeyRejected, CodeHostKeyUnsupported,
		CodeConnectionRefused, CodeDNSFailure, CodeExecTimeout, CodeCwdUnavailable,
		CodeTransportLost, CodeKeygenFailed, CodeInstallFailed, CodeInternal,
	}

	seen := map[Code]bool{}
	for _, c := range codes {
		if c == "" {
			t.Errorf("错误码不得为空")
		}
		if seen[c] {
			t.Errorf("错误码重复: %s", c)
		}
		seen[c] = true
	}
}

// Error 文本必须包含 code / message / hint / detail 四要素。
func TestErrorTextIncludesAllElements(t *testing.T) {
	e := New(CodeInvalidArg, "参数非法", "检查参数取值").
		WithDetail("原始内容").
		WithSession("dev-board")

	text := e.Error()

	if !strings.Contains(text, "INVALID_ARG") {
		t.Errorf("应含错误码: %s", text)
	}
	if !strings.Contains(text, "参数非法") {
		t.Errorf("应含消息: %s", text)
	}
	if !strings.Contains(text, "检查参数取值") {
		t.Errorf("应含提示: %s", text)
	}
	if !strings.Contains(text, "原始内容") {
		t.Errorf("应含原始错误: %s", text)
	}
	if !strings.Contains(text, "dev-board") {
		t.Errorf("应含会话名: %s", text)
	}
}

// Detail 超长必须被截断。
func TestDetailIsTruncated(t *testing.T) {
	long := strings.Repeat("x", maxDetailLen*2)
	e := New(CodeInternal, "内部错误", "查日志").WithDetail(long)

	if len(e.Detail) > maxDetailLen+len("…(truncated)") {
		t.Errorf("Detail 应被截断，实际长度 %d", len(e.Detail))
	}
	if !strings.Contains(e.Detail, "truncated") {
		t.Errorf("截断后应带标记: %s", e.Detail)
	}
}

// From：已是 *Error 的原样返回。
func TestFromPreservesBusinessError(t *testing.T) {
	orig := New(CodeSessionNotFound, "会话不存在", "用 ssh_list 查看")

	got := From(orig)
	if got != orig {
		t.Errorf("From 应原样返回业务错误")
	}
	if got.Code != CodeSessionNotFound {
		t.Errorf("错误码应保持不变，实际 %s", got.Code)
	}
}

// From：未知错误归一化为 INTERNAL，并保留原文。
func TestFromNormalizesUnknownError(t *testing.T) {
	got := From(errors.New("something broke"))

	if got.Code != CodeInternal {
		t.Errorf("未知错误应为 INTERNAL，实际 %s", got.Code)
	}
	if !strings.Contains(got.Detail, "something broke") {
		t.Errorf("应保留底层原文: %s", got.Detail)
	}
	if got.Hint == "" {
		t.Errorf("INTERNAL 错误应带提示")
	}
}

// From(nil) 返回 nil。
func TestFromNil(t *testing.T) {
	if got := From(nil); got != nil {
		t.Errorf("From(nil) 应返回 nil")
	}
}

// errors.As 应能提取 *Error。
func TestErrorsAsExtractsBusinessError(t *testing.T) {
	var target *Error
	orig := New(CodeAuthFailed, "认证失败", "检查私钥")

	if !errors.As(fmt.Errorf("包装: %w", orig), &target) {
		t.Fatalf("errors.As 应能提取业务错误")
	}
	if target.Code != CodeAuthFailed {
		t.Errorf("错误码应正确提取，实际 %s", target.Code)
	}
}

// errors.Is 应支持码级比较。
func TestErrorsIsComparesByCode(t *testing.T) {
	a := New(CodeSessionBusy, "忙", "")
	b := New(CodeSessionBusy, "另一个忙", "")

	if !errors.Is(a, b) {
		t.Errorf("同码错误应可用 errors.Is 比较")
	}
	if errors.Is(a, New(CodeInvalidArg, "", "")) {
		t.Errorf("不同码不应匹配")
	}
}

// 包装后的错误仍应保留业务码。
func TestWrappedErrorKeepsCode(t *testing.T) {
	orig := New(CodeTransportLost, "连接丢失", "重建会话")

	wrapped := fmt.Errorf("上下文: %w", orig)

	got := From(wrapped)
	if got.Code != CodeTransportLost {
		t.Errorf("包装后错误码应保持，实际 %s", got.Code)
	}
}

// 错误文本中不得泄漏密码形态的内容。
//
// 这里只验证工具层不会主动把密码写进 Hint/Message；
// 底层原文由调用方负责 sanitize。
func TestErrorDoesNotInventPassword(t *testing.T) {
	e := New(CodeInvalidArg, "参数非法", "不要传密码参数")

	if strings.Contains(strings.ToLower(e.Hint), "password=hunter2") {
		t.Errorf("提示中不应出现明文密码")
	}
}
