package tools

import (
	"path/filepath"
	"strings"
)

// ---------------------------------------------------------------------------
// 排除模式匹配
// ---------------------------------------------------------------------------

// matchExclude 判断相对路径是否命中排除模式。
//
// 语义参照 .gitignore，刻意做得可预期：
//   - 模式里含 "/"：按整条相对路径匹配，** 可跨层级；
//   - 模式里不含 "/"：匹配任意层级的 basename（如 "*.log" 命中 a/b/c.log）；
//   - "*" 匹配单个路径段内的任意字符，"?" 匹配单个字符。
//
// 之所以自己实现而不借 filepath.Match：filepath.Match 的 * 不跨 "/",
// 也无法表达 "**"，且它按操作系统分隔符处理，Windows 上行为与远端不一致。
func matchExclude(pattern, relPath string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}

	relPath = strings.Trim(filepath.ToSlash(relPath), "/")
	patSegs := splitPatternSegments(pattern)
	pathSegs := splitPatternSegments(relPath)

	// 无 "/" 的模式：按 basename 匹配任意层级。
	if !strings.Contains(pattern, "/") {
		if len(patSegs) != 1 {
			return false
		}
		for _, seg := range pathSegs {
			if matchSegment(patSegs[0], seg) {
				return true
			}
		}
		return false
	}

	return matchSegments(patSegs, pathSegs)
}

// splitPatternSegments 按 "/" 切分模式或路径，忽略空段。
func splitPatternSegments(s string) []string {
	s = filepath.ToSlash(s)
	parts := strings.Split(s, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

// matchSegments 逐段匹配，支持 ** 跨层级。
func matchSegments(pat, seg []string) bool {
	if len(pat) == 0 {
		return len(seg) == 0
	}
	if pat[0] == "**" {
		// ** 匹配 0..n 段，递归尝试所有切分点。
		for i := 0; i <= len(seg); i++ {
			if matchSegments(pat[1:], seg[i:]) {
				return true
			}
		}
		return false
	}
	if len(seg) == 0 {
		return false
	}
	if !matchSegment(pat[0], seg[0]) {
		return false
	}
	return matchSegments(pat[1:], seg[1:])
}

// matchSegment 在单个路径段内做通配匹配。
//
// 用经典的贪心回溯算法处理 * 与 ?，按 rune 比较，
// 避免多字节字符被当成多个字节。
func matchSegment(pattern, s string) bool {
	pat := []rune(pattern)
	str := []rune(s)

	pi, si := 0, 0
	starIdx := -1
	starMatch := 0

	for si < len(str) {
		switch {
		case pi < len(pat) && (pat[pi] == '?' || pat[pi] == str[si]):
			pi++
			si++
		case pi < len(pat) && pat[pi] == '*':
			starIdx = pi
			starMatch = si
			pi++
		case starIdx >= 0:
			// 回溯：让上一个 * 多吞一个字符。
			pi = starIdx + 1
			starMatch++
			si = starMatch
		default:
			return false
		}
	}

	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}
