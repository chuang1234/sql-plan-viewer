package advise

import (
	"regexp"
	"sort"
	"strings"
)

// 这个文件只做一件事：从 SQL 原文里抠出"哪些表参与了、每张表的列被用在哪"。
// 不追求完整 SQL 解析——够用即可，判断错了顶多是不给建议，不会给出危险建议。

// tableRef 是 FROM / JOIN 里出现的一张表。
type tableRef struct {
	Table string // 表名（可能带 schema 前缀）
	Alias string // 别名，没有别名时留空
	Kind  string // JOIN / LEFT JOIN / RIGHT JOIN / FULL JOIN / CROSS JOIN
}

// clauseKeyword 是会被当作分段边界的顶层关键字。
var clauseKeywords = []string{
	"select", "from", "where", "group by", "having", "order by",
	"window", "limit", "offset", "fetch", "union", "intersect", "except", "returning",
}

// sqlKeywords 是可能被误认成表别名的关键字。
var sqlKeywords = map[string]bool{
	"on": true, "using": true, "where": true, "group": true, "order": true,
	"having": true, "limit": true, "offset": true, "join": true, "left": true,
	"right": true, "inner": true, "outer": true, "full": true, "cross": true,
	"union": true, "window": true, "for": true, "and": true, "or": true,
	"as": true, "set": true, "values": true, "select": true, "from": true,
	"lateral": true, "natural": true, "fetch": true, "only": true, "nulls": true,
}

type section struct {
	name string
	text string
}

// splitSections 按括号深度 0 处的顶层关键字把 SQL 切开。
// 子查询里的内容会被归到外层段落，这偏保守：宁可视作"被引用"，也不误报冗余。
func splitSections(s string) []section {
	lower := strings.ToLower(s)
	var out []section
	depth := 0
	cur := ""
	start := 0

	for i := 0; i < len(lower); i++ {
		c := lower[i]
		switch c {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case '\'', '"', '`':
			// 跳过引号内的内容，避免把字符串里的单词当关键字
			q := c
			for i++; i < len(lower) && lower[i] != q; i++ {
			}
		default:
			if depth != 0 || !isWordStart(lower, i) {
				continue
			}
			if name, n := matchClause(lower[i:]); n > 0 {
				label := cur
				if label == "" {
					label = "head"
				}
				if i > start {
					out = append(out, section{name: label, text: s[start:i]})
				}
				cur = name
				i += n - 1
				start = i + 1
			}
		}
	}
	if start < len(s) {
		label := cur
		if label == "" {
			label = "head"
		}
		out = append(out, section{name: label, text: s[start:]})
	}
	return out
}

func isWordStart(s string, i int) bool {
	if i == 0 {
		return true
	}
	c := s[i-1]
	return !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') && c != '_' && c != '$'
}

// matchClause 判断 s 是否以某个顶层关键字开头，返回关键字名与长度。
func matchClause(s string) (string, int) {
	for _, k := range clauseKeywords {
		if !strings.HasPrefix(s, k) {
			continue
		}
		if len(s) > len(k) {
			c := s[len(k)]
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
				continue
			}
		}
		return k, len(k)
	}
	return "", 0
}

var reFromJoin = regexp.MustCompile("(?i)\\b(?:from|join)\\s+((?:[a-z_][\\w$]*|\"[^\"]+\"|`[^`]+`)(?:\\s*\\.\\s*(?:[a-z_][\\w$]*|\"[^\"]+\"|`[^`]+`))?)\\s*(?:as\\s+)?([a-z_][\\w$]*)?")

// parseTables 抽出 FROM / JOIN 后面的表与别名。
func parseTables(sql string) []tableRef {
	var refs []tableRef
	seen := map[string]bool{}
	for _, m := range reFromJoin.FindAllStringSubmatchIndex(sql, -1) {
		table := cleanIdent(sql[m[2]:m[3]])
		alias := ""
		if m[4] >= 0 {
			alias = strings.ToLower(sql[m[4]:m[5]])
		}
		if sqlKeywords[alias] {
			alias = ""
		}
		key := strings.ToLower(table) + "|" + alias
		if seen[key] {
			continue
		}
		seen[key] = true
		refs = append(refs, tableRef{
			Table: table,
			Alias: alias,
			Kind:  joinKind(sql, m[0]),
		})
	}
	return refs
}

// joinKind 看 JOIN 关键字前面有没有 LEFT / RIGHT / FULL / CROSS。
func joinKind(sql string, at int) string {
	from := at - 24
	if from < 0 {
		from = 0
	}
	pre := strings.ToUpper(sql[from:at])
	switch {
	case strings.Contains(pre, "FULL"):
		return "FULL JOIN"
	case strings.Contains(pre, "RIGHT"):
		return "RIGHT JOIN"
	case strings.Contains(pre, "LEFT"):
		return "LEFT JOIN"
	case strings.Contains(pre, "CROSS"):
		return "CROSS JOIN"
	}
	return "JOIN"
}

func cleanIdent(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\"", "")
	s = strings.ReplaceAll(s, "`", "")
	s = regexp.MustCompile(`\s*\.\s*`).ReplaceAllString(s, ".")
	return s
}

// baseName 去掉 schema 前缀，用于拼索引名。
func baseName(s string) string {
	if i := strings.LastIndex(s, "."); i >= 0 {
		return s[i+1:]
	}
	return s
}

// refCount 数 "别名." 在给定文本里出现了几次。
func refCount(text, alias string) int {
	if alias == "" {
		return 0
	}
	re := regexp.MustCompile("(?i)\\b" + regexp.QuoteMeta(alias) + "\\s*\\.")
	return len(re.FindAllStringIndex(text, -1))
}

// projectedText 返回除 from 段以外的所有文本——也就是"真正使用列"的地方。
func projectedText(sql string) string {
	var b strings.Builder
	for _, s := range splitSections(sql) {
		if s.name == "from" {
			continue
		}
		b.WriteString(s.text)
		b.WriteString("\n")
	}
	return b.String()
}

var reQualified = regexp.MustCompile("(?i)\\b([a-z_][\\w$]*)\\s*\\.\\s*(\\*|[a-z_][\\w$]*)")

// columnsByAlias 汇总每个别名下被引用到的列（去重、保序）。
func columnsByAlias(sql string) map[string][]string {
	usage := map[string][]string{}
	seen := map[string]bool{}
	for _, m := range reQualified.FindAllStringSubmatch(sql, -1) {
		a := strings.ToLower(m[1])
		c := strings.ToLower(m[2])
		key := a + "." + c
		if seen[key] {
			continue
		}
		seen[key] = true
		usage[a] = append(usage[a], c)
	}
	for k := range usage {
		sort.Strings(usage[k])
	}
	return usage
}

var reOnPair = regexp.MustCompile("(?i)\\bon\\s+([a-z_][\\w$]*)\\s*\\.\\s*([a-z_][\\w$]*)\\s*=\\s*([a-z_][\\w$]*)\\s*\\.\\s*([a-z_][\\w$]*)")

// joinColumns 找出 targetAlias 与其它表之间的等值连接列，
// 返回 target 这一侧的列名和对面那一侧的列名。
func joinColumns(sql, targetAlias string) (own, other string, ok bool) {
	for _, m := range reOnPair.FindAllStringSubmatch(sql, -1) {
		a1, c1 := strings.ToLower(m[1]), strings.ToLower(m[2])
		a2, c2 := strings.ToLower(m[3]), strings.ToLower(m[4])
		if a1 == targetAlias {
			return c1, c2, true
		}
		if a2 == targetAlias {
			return c2, c1, true
		}
	}
	return "", "", false
}

var reEqCol = regexp.MustCompile("(?i)\\b([a-z_][\\w$]*)\\s*(?:=|~~\\*?|!~~\\*?|\\bin\\b|\\bis\\b)")
var reRangeCol = regexp.MustCompile("(?i)\\b([a-z_][\\w$]*)\\s*(?:<>|!=|<=|>=|<|>|\\bbetween\\b)")

// filterColumns 从执行计划的 Filter 文本里猜出用到的列名。
// 等值条件排在前面、范围条件排在后面——B-tree 索引里这个顺序利用率最高。
func filterColumns(filter string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(m []string) {
		for _, raw := range m {
			c := strings.ToLower(raw)
			if c == "and" || c == "or" || c == "not" || seen[c] {
				continue
			}
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, m := range reEqCol.FindAllStringSubmatch(filter, -1) {
		add(m[1:])
	}
	for _, m := range reRangeCol.FindAllStringSubmatch(filter, -1) {
		add(m[1:])
	}
	return out
}
