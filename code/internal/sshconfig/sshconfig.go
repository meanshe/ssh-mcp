// Package sshconfig 解析 OpenSSH 的 ssh_config(5) 配置文件。
//
// 只实现本项目需要的子集：Host 别名匹配、HostName / User / Port /
// IdentityFile / HostKeyAlias，以及 Include 展开。
//
// 语义对齐 OpenSSH：
//   - 主机名与 pattern 的匹配大小写不敏感
//   - pattern 支持 * 与 ?
//   - '!' 前缀表示排除
//   - 同一参数取第一次取到的值（first wins）
//   - 首个 Host 之前出现的参数等价于 Host *（全局默认）
//   - Match 块不参与解析（其后的参数一律忽略）
//
// 本包只做解析，不做任何连接，也不修改磁盘上的文件。
package sshconfig

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Entry 是一个 Host 别名解析后的连接参数。
type Entry struct {
	Alias        string `json:"alias"`
	HostName     string `json:"host_name"`
	User         string `json:"user"`
	Port         int    `json:"port"`
	IdentityFile string `json:"identity_file"`
	HostKeyAlias string `json:"host_key_alias"`
	Source       string `json:"source"`
	Line         int    `json:"line"`

	// Matched 表示有 Host 块命中该名称。
	// 注意隐含的全局块等价于 Host *，因此任何名称都会 Matched。
	Matched bool `json:"matched"`
	// Literal 表示有字面量（非通配）pattern 命中该名称 ——
	// 该名称是配置里真实存在的别名，可以直接作为 ssh_start 的 host。
	Literal bool `json:"literal"`
	// HostNameLiteral 表示 HostName 来自字面量块，而不是通配块。
	HostNameLiteral bool `json:"host_name_literal"`
}

// Target 返回实际要连接的主机：HostName 优先，缺省回落到别名本身。
func (e *Entry) Target() string {
	if e.HostName != "" {
		return e.HostName
	}
	return e.Alias
}

// kv 是块内的一条 "关键字 = 值"。
type kv struct {
	key   string
	value string
}

// block 是一个 Host 块（顶层参数视为隐含的 Host * 块）。
type block struct {
	patterns []string
	values   []kv
	file     string
	line     int
	// implicit 标记隐含的全局块（首个 Host 之前的参数）。
	implicit bool
}

// Config 是解析后的 ssh config 集合。
type Config struct {
	path   string
	blocks []*block
}

// Path 返回本配置对应的文件路径。
func (c *Config) Path() string { return c.path }

// maxIncludeDepth 限制 Include 递归深度，防止自包含导致死循环。
const maxIncludeDepth = 16

// Load 解析指定的 ssh config 文件。
//
// 文件不存在时返回空配置与 nil 错误 —— 没有 ~/.ssh/config 是正常状态，
// 不是故障。语法错误会返回错误与一个非 nil 的空配置，调用方既能拿到
// 错误信息，也能安全地继续使用。
func Load(path string) (*Config, error) {
	cfg := &Config{path: path}
	if path == "" {
		return cfg, nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("读取 ssh config %s 失败: %w", path, err)
	}

	lines, err := expandFile(path, 0, map[string]bool{})
	if err != nil {
		return cfg, err
	}

	// 首个 Host 之前收集到的参数等价于隐含的 Host * 块。
	// 它在文件中位置最靠前，按 first-wins 规则优先级最高，因此放在
	// blocks 的最前面参与 Lookup。
	global := &block{patterns: []string{"*"}, file: path, implicit: true}
	cfg.blocks = append(cfg.blocks, global)

	current := global
	for _, l := range lines {
		keyword, args, ok := parseConfigLine(l.text)
		if !ok {
			continue
		}
		switch strings.ToLower(keyword) {
		case "host":
			b := &block{patterns: args, file: l.file, line: l.num}
			cfg.blocks = append(cfg.blocks, b)
			current = b
		case "include":
			// 已在展开阶段处理，此处不会命中。
		case "match":
			// 不支持 Match 条件块：其后的参数一律忽略，直到下一个 Host。
			current = nil
		default:
			if current != nil {
				current.values = append(current.values, kv{
					key:   strings.ToLower(keyword),
					value: args[0],
				})
			}
		}
	}
	return cfg, nil
}

// Lookup 按别名查找连接参数。别名匹配大小写不敏感。
//
// 第二个返回值 ok 表示「该名称在配置里是一个被声明的目标」：
//
//	ok == true  →  被某个明确的 Host 块声明（字面量别名或受限通配，
//	               如 Host dev / Host *.example.com），可直接作为
//	               ssh_start 的 host
//	ok == false →  只被隐含的全局块或纯 Host * 覆盖，按字面主机名处理
//
// 即使 ok == false，返回的 Entry 仍携带解析到的参数（User / Port /
// IdentityFile 来自 Host * 或全局块），因为 OpenSSH 也会这样继承。
//
// 与 OpenSSH 的两处刻意差异：
//  1. OpenSSH 会把纯 Host * 块里的 HostName 套用到任意主机名上，
//     本实现不采纳 —— 否则直接填 IP 的调用会被静默改道到别的主机。
//     User / Port / IdentityFile 仍然照常继承。
//  2. 纯 Host * 命中不算「声明了目标」，ok 为 false。
func (c *Config) Lookup(alias string) (*Entry, bool) {
	if c == nil || alias == "" {
		return nil, false
	}

	e := &Entry{Alias: alias, Source: c.path}

	// 第一遍：按 first-wins 选出每个参数来自哪个块。
	type picked struct {
		value     string
		adoptable bool // 来源块是否明确声明了目标
	}
	chosen := map[string]picked{}
	matched := false
	literal := false
	specific := false

	for _, b := range c.blocks {
		active, lit := b.matchPatterns(alias)
		if !active {
			continue
		}
		matched = true
		if lit {
			literal = true
		}
		// blanket 块（纯 Host *）只提供默认值，不算声明了目标。
		adopt := b.specific()
		if adopt {
			specific = true
		}
		for _, item := range b.values {
			if _, ok := chosen[item.key]; ok {
				// first wins：第一次取到的值生效。
				continue
			}
			switch item.key {
			case "hostname", "user", "port", "identityfile", "hostkeyalias":
				chosen[item.key] = picked{value: item.value, adoptable: adopt}
			}
		}
	}

	if !matched {
		// 没有任何块命中：返回空 Entry，调用方按字面主机名处理。
		e.Matched = false
		return e, false
	}

	// 第二遍：展开 token。User / Port 先定，HostName 里的 %r / %p
	// 才能拿到最终值。
	if p, ok := chosen["user"]; ok {
		e.User = expandTokens(p.value, alias, "", 0)
	}
	if p, ok := chosen["port"]; ok {
		if n, err := strconv.Atoi(strings.TrimSpace(p.value)); err == nil && n > 0 && n <= 65535 {
			e.Port = n
		}
	}
	if p, ok := chosen["hostname"]; ok {
		e.HostName = expandTokens(p.value, alias, e.User, e.Port)
		e.HostNameLiteral = p.adoptable
	}
	if p, ok := chosen["identityfile"]; ok {
		e.IdentityFile = expandTilde(p.value)
	}
	if p, ok := chosen["hostkeyalias"]; ok {
		e.HostKeyAlias = p.value
	}

	e.Matched = true
	e.Literal = literal
	// ok 为真表示该名称被配置明确声明过（字面量别名或受限通配）。
	// 纯 Host * 与隐含全局块只提供默认值，不算声明。
	return e, specific
}

// List 返回全部 Host 别名，按别名排序。
//
// 只有字面量 pattern 才是「可建立会话的目标」，通配块（Host * /
// Host *.example.com）不出现在列表里。
func (c *Config) List() []Entry {
	if c == nil {
		return []Entry{}
	}
	seen := map[string]bool{}
	out := make([]Entry, 0, len(c.blocks))
	for _, b := range c.blocks {
		for _, p := range b.patterns {
			// 只列出具体别名，通配符不是可建立会话的目标。
			if strings.ContainsAny(p, "*?") || strings.HasPrefix(p, "!") {
				continue
			}
			key := strings.ToLower(p)
			if seen[key] {
				continue
			}
			seen[key] = true
			e, ok := c.Lookup(p)
			if !ok {
				continue
			}
			e.Source = b.file
			e.Line = b.line
			out = append(out, *e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Alias) < strings.ToLower(out[j].Alias)
	})
	return out
}

// specific 判断该块是否明确声明了目标主机。
//
// 纯 "Host *" 与隐含的全局块只提供默认值，不算声明 —— 否则任意
// 字符串都会被当成配置里的主机目标。
func (b *block) specific() bool {
	for _, p := range b.patterns {
		if strings.HasPrefix(p, "!") {
			continue
		}
		if p != "*" {
			return true
		}
	}
	return false
}

// matchPatterns 判断该块是否对给定别名生效。
//
// 对齐 OpenSSH 的 Host 模式语义：
//   - 块内任一否定模式（'!' 前缀）命中 → 整块不生效
//   - 否则至少一个正向模式命中 → 整块生效
//
// 否定模式是「否决」而非「反向赋值」：Host !secret 对 secret 不生效，
// 但因为块内没有正向模式，它对其他主机同样不生效。
//
// 第二个返回值表示是否有字面量（非通配）正向模式命中 —— 这决定了
// 该名称是不是配置里真实存在的别名。
func (b *block) matchPatterns(alias string) (active bool, literal bool) {
	// 第一轮：否定模式优先，命中即否决整块。
	for _, p := range b.patterns {
		if !strings.HasPrefix(p, "!") {
			continue
		}
		if globMatch(p[1:], alias) {
			return false, false
		}
	}

	// 第二轮：正向模式命中即生效。
	for _, p := range b.patterns {
		if strings.HasPrefix(p, "!") {
			continue
		}
		if !globMatch(p, alias) {
			continue
		}
		active = true
		if !strings.ContainsAny(p, "*?") {
			literal = true
		}
	}
	return active, literal
}

// sourceLine 是展开后的一行，保留来源文件与行号以便回报错误位置。
type sourceLine struct {
	file string
	num  int
	text string
}

// expandFile 读取文件并把 Include 指令就地展开为行序列。
func expandFile(path string, depth int, visited map[string]bool) ([]sourceLine, error) {
	if depth > maxIncludeDepth {
		return nil, fmt.Errorf("ssh config %s 的 Include 嵌套超过 %d 层", path, maxIncludeDepth)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if visited[abs] {
		// 同一文件被重复 Include 是允许的；递归自包含由深度上限兜底。
		return nil, nil
	}
	visited[abs] = true
	defer delete(visited, abs)

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("打开 ssh config %s 失败: %w", path, err)
	}
	defer f.Close()

	var out []sourceLine
	sc := bufio.NewScanner(f)
	num := 0
	for sc.Scan() {
		num++
		text := sc.Text()

		keyword, args, ok := parseConfigLine(text)
		if ok && strings.ToLower(keyword) == "include" {
			for _, inc := range expandIncludePaths(args, filepath.Dir(path)) {
				sub, err := expandFile(inc, depth+1, visited)
				if err != nil {
					return nil, err
				}
				out = append(out, sub...)
			}
			continue
		}
		out = append(out, sourceLine{file: path, num: num, text: text})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("读取 ssh config %s 失败: %w", path, err)
	}
	return out, nil
}

// expandIncludePaths 把 Include 的参数展开成实际存在的文件路径列表。
//
// 相对路径按 OpenSSH 约定先在当前文件所在目录找，再在 ~/.ssh 下找。
func expandIncludePaths(patterns []string, baseDir string) []string {
	var out []string
	seen := map[string]bool{}

	add := func(paths []string) {
		for _, p := range paths {
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
		}
	}

	for _, raw := range patterns {
		p := expandTilde(raw)
		if filepath.IsAbs(p) {
			if m, err := filepath.Glob(p); err == nil {
				add(m)
			}
			continue
		}
		var cands []string
		if m, err := filepath.Glob(filepath.Join(baseDir, p)); err == nil {
			cands = append(cands, m...)
		}
		if home, err := os.UserHomeDir(); err == nil {
			if m, err := filepath.Glob(filepath.Join(home, ".ssh", p)); err == nil {
				cands = append(cands, m...)
			}
		}
		add(cands)
	}
	return out
}

// parseConfigLine 解析一行，返回关键字与参数列表。
//
// 支持 "Keyword value"、"Keyword=value" 与 "Keyword = value" 三种写法，
// 值可用双引号包裹以容纳空格。
//
// 注释规则对齐 OpenSSH：
//   - 整行以 # 开头 → 注释
//   - 值后面「空格 + #」→ 注释，其后内容丢弃
//   - 值中间的 #（前面无空格，如 ro#ot）→ 值的一部分
//   - 双引号内的 # → 值的一部分
func parseConfigLine(raw string) (string, []string, bool) {
	line := strings.TrimSpace(raw)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", nil, false
	}

	idx := strings.IndexAny(line, " \t=")
	if idx < 0 {
		return "", nil, false
	}
	keyword := strings.TrimSpace(line[:idx])
	if keyword == "" {
		return "", nil, false
	}

	rest := strings.TrimSpace(line[idx+1:])
	rest = strings.TrimSpace(strings.TrimPrefix(rest, "="))
	if rest == "" {
		return "", nil, false
	}
	args := splitArgs(rest)
	if len(args) == 0 {
		return "", nil, false
	}
	return keyword, args, true
}

// splitArgs 按空白切分参数，保留双引号内的空格。
//
// 引号外的「空白 + #」开始注释，其后内容丢弃；引号内的 # 是普通字符。
func splitArgs(s string) []string {
	var (
		out     []string
		cur     strings.Builder
		inQuote bool
		has     bool
	)
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
			has = true
		case r == '#' && !inQuote && !has:
			// 处于参数起始位置的 # 是注释标记（前面是空白）。
			// 若当前正在累积参数，则 # 属于值本身。
			return out
		case (r == ' ' || r == '\t') && !inQuote:
			if has {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if has {
		out = append(out, cur.String())
	}
	return out
}

// globMatch 是大小写不敏感的 glob 匹配，只支持 * 与 ?。
//
// 主机名与 pattern 在 OpenSSH 中是大小写不敏感的，因此这里统一小写比较。
func globMatch(pattern, name string) bool {
	p := strings.ToLower(pattern)
	n := strings.ToLower(name)

	pi, ni := 0, 0
	star, mark := -1, 0
	for ni < len(n) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == n[ni]):
			pi++
			ni++
		case pi < len(p) && p[pi] == '*':
			star = pi
			mark = ni
			pi++
		case star != -1:
			pi = star + 1
			mark++
			ni = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// expandTokens 展开 HostName / User 里的 %h %r %p %% 占位符。
//
// %h = 别名（本次要连接的主机名）
// %r = 解析后的登录用户名
// %p = 解析后的端口
// %% = 字面量 %
func expandTokens(value, alias, user string, port int) string {
	r := strings.NewReplacer(
		"%h", alias,
		"%r", user,
		"%p", strconv.Itoa(port),
		"%%", "%",
	)
	return r.Replace(value)
}

// expandTilde 把路径开头的 ~ 展开为用户主目录。
func expandTilde(p string) string {
	if p == "" {
		return p
	}
	if p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, `~\`) {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}
