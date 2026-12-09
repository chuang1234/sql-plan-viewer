// Package guard 对用户输入的 SQL 做只读校验。
//
// 设计原则：宁可误杀，不可放过。真正的兜底是数据库侧的只读会话
// （见 internal/store 的 harden），这里负责尽早、可解释地拒绝，
// 并且把"为什么被拒"明明白白展示给用户。
//
// 允许的语句只有两种：SELECT 和 WITH ... SELECT。
// 任何其他语句（EXPLAIN 前缀、SHOW、DML、DDL、过程调用）一律拒绝。
package guard

import (
	"errors"
	"strings"
	"unicode"
)

var (
	errUnclosedComment = errors.New("存在未闭合的注释 /* ... */")
	errUnclosedString  = errors.New("存在未闭合的字符串引号")
)

// Check 是一条校验项的结果，直接展示在界面上。
type Check struct {
	Label  string `json:"label"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Report 是一次校验的完整结论。
type Report struct {
	Allowed   bool    `json:"allowed"`
	Statement string  `json:"statement"`
	Reason    string  `json:"reason"`
	Checks    []Check `json:"checks"`
	Digest    string  `json:"digest"`
}

// 出现在 SELECT 内部就可能造成影响的词。
// 注意：不做"全词黑名单"式的粗暴拦截（比如不拦 comment、status 这类常见列名），
// 因为语句首词已经被限定为 SELECT/WITH，DDL 无法出现，真正需要防的是：
// 数据修改子句、CTE 中的写操作、SELECT INTO、加锁读、以及会写盘的函数。
var dangerousWords = map[string]string{
	"insert":   "INSERT",
	"update":   "UPDATE",
	"delete":   "DELETE",
	"replace":  "REPLACE",
	"merge":    "MERGE",
	"upsert":   "UPSERT",
	"truncate": "TRUNCATE",
	"create":   "CREATE",
	"alter":    "ALTER",
	"drop":     "DROP",
	"rename":   "RENAME",
	"grant":    "GRANT",
	"revoke":   "REVOKE",
	"call":     "CALL",
	"execute":  "EXECUTE",
	"exec":     "EXEC",
	"prepare":  "PREPARE",
	"into":     "INTO（SELECT INTO / OUTFILE 可能建表或写文件）",
	"outfile":  "OUTFILE",
	"dumpfile": "DUMPFILE",
	"copy":     "COPY",
	"vacuum":   "VACUUM",
	"reindex":  "REINDEX",
	"cluster":  "CLUSTER",
	"attach":   "ATTACH",
	"detach":   "DETACH",
	"pragma":   "PRAGMA",
	"lock":     "LOCK",
	"unlock":   "UNLOCK",
	"listen":   "LISTEN",
	"notify":   "NOTIFY",
	"unlisten": "UNLISTEN",
	"declare":  "DECLARE",
	"load":     "LOAD",
}

// 会写数据、写文件、锁资源、或耗尽资源的函数。检测方式是"标识符 + 左括号"。
var dangerousFuncs = map[string]string{
	"nextval":                 "nextval 会推进序列",
	"setval":                  "setval 会改序列值",
	"lo_import":               "lo_import 会写大对象",
	"lo_export":               "lo_export 会写文件",
	"lo_create":               "lo_create 会创建大对象",
	"lo_unlink":               "lo_unlink 会删除大对象",
	"lo_put":                  "lo_put 会写大对象",
	"dblink":                  "dblink 可执行远端语句",
	"dblink_exec":             "dblink_exec 可在远端执行任意语句",
	"pg_read_file":            "pg_read_file 读取服务器文件",
	"pg_read_binary_file":     "pg_read_binary_file 读取服务器文件",
	"pg_ls_dir":               "pg_ls_dir 遍历服务器目录",
	"pg_write_file":           "pg_write_file 写服务器文件",
	"pg_terminate_backend":    "pg_terminate_backend 会杀掉连接",
	"pg_cancel_backend":       "pg_cancel_backend 会取消他人查询",
	"pg_reload_conf":          "pg_reload_conf 会重载配置",
	"pg_rotate_logfile":       "pg_rotate_logfile 会切换日志",
	"pg_switch_wal":           "pg_switch_wal 会切换 WAL",
	"pg_create_restore_point": "pg_create_restore_point 会写入 WAL",
	"pg_advisory_lock":        "会话级锁",
	"pg_advisory_xact_lock":   "会话级锁",
	"pg_try_advisory_lock":    "会话级锁",
	"pg_export_snapshot":      "导出快照",
	"get_lock":                "MySQL 命名锁",
	"release_lock":            "MySQL 命名锁",
	"release_all_locks":       "MySQL 命名锁",
	"sys_exec":                "sys_exec 可执行系统命令",
	"sys_eval":                "sys_eval 可执行系统命令",
	"benchmark":               "benchmark 会压满 CPU",
	"sleep":                   "sleep 会拖住连接",
	"pg_sleep":                "pg_sleep 会拖住连接",
}

// Inspect 校验一条 SQL，返回是否允许执行以及原因。
func Inspect(sqlText string) Report {
	rep := Report{
		Statement: "-",
		Digest:    "",
	}

	trimmed := strings.TrimSpace(sqlText)
	if trimmed == "" {
		rep.Checks = []Check{{Label: "语句非空", OK: false, Detail: "没有输入任何 SQL"}}
		rep.Reason = "请输入要分析的查询语句"
		return rep
	}

	skel, err := skeleton(trimmed)
	if err != nil {
		rep.Checks = []Check{{Label: "语法预处理", OK: false, Detail: err.Error()}}
		rep.Reason = "无法解析该语句：" + err.Error()
		return rep
	}
	if len(skel) > 800 {
		rep.Digest = skel[:800] + "…"
	} else {
		rep.Digest = skel
	}

	toks := tokenize(skel)

	// 1. 语句类型
	first := ""
	firstIdx := -1
	for i, t := range toks {
		if t == "(" {
			continue
		}
		first, firstIdx = t, i
		break
	}
	switch first {
	case "select":
		rep.Statement = "SELECT"
	case "with":
		rep.Statement = "WITH"
	case "explain":
		rep.Checks = append(rep.Checks, Check{Label: "语句类型", OK: false, Detail: "请粘贴原始查询语句，不要带 EXPLAIN 前缀，程序会自动生成"})
		rep.Reason = "语句不允许带 EXPLAIN 前缀"
		return rep
	default:
		detail := "只允许 SELECT 与 WITH 查询"
		if first == "" {
			detail = "未识别到有效语句"
		} else {
			detail = "检测到语句以 " + strings.ToUpper(first) + " 开头，只允许 SELECT / WITH"
		}
		rep.Checks = append(rep.Checks, Check{Label: "语句类型", OK: false, Detail: detail})
		rep.Reason = detail
		return rep
	}
	rep.Checks = append(rep.Checks, Check{Label: "语句类型", OK: true, Detail: rep.Statement + " 查询，只读"})

	// 2. 单条语句
	semiCount := 0
	semiIdx := -1
	for i, t := range toks {
		if t == ";" {
			semiCount++
			semiIdx = i
		}
	}
	if semiCount > 1 || (semiCount == 1 && semiIdx != len(toks)-1) {
		rep.Checks = append(rep.Checks, Check{Label: "单条语句", OK: false, Detail: "检测到多条语句，请一次只提交一条查询"})
		rep.Reason = "一次只能分析一条语句"
		return rep
	}
	rep.Checks = append(rep.Checks, Check{Label: "单条语句", OK: true, Detail: "仅包含一条语句"})

	// 3. 危险关键字（按词判断，字符串与注释已被剔除）
	hitWords := make([]string, 0, 2)
	for _, t := range toks {
		if name, ok := dangerousWords[t]; ok {
			hitWords = append(hitWords, name)
		}
	}
	if len(hitWords) > 0 {
		detail := "检测到写操作相关关键字：" + strings.Join(dedupe(hitWords), "、")
		rep.Checks = append(rep.Checks, Check{Label: "无数据修改", OK: false, Detail: detail})
		rep.Reason = detail
		return rep
	}
	rep.Checks = append(rep.Checks, Check{Label: "无数据修改", OK: true, Detail: "未出现 INSERT/UPDATE/DELETE/DDL 等关键字"})

	// 4. 危险函数调用
	hitFuncs := make([]string, 0, 2)
	for i := 0; i+1 < len(toks); i++ {
		if toks[i+1] != "(" {
			continue
		}
		if why, ok := dangerousFuncs[toks[i]]; ok {
			hitFuncs = append(hitFuncs, toks[i]+"："+why)
		}
	}
	if len(hitFuncs) > 0 {
		detail := strings.Join(dedupe(hitFuncs), "；")
		rep.Checks = append(rep.Checks, Check{Label: "无危险函数", OK: false, Detail: detail})
		rep.Reason = detail
		return rep
	}
	rep.Checks = append(rep.Checks, Check{Label: "无危险函数", OK: true, Detail: "未调用写盘、锁资源类函数"})

	// 5. 加锁读：FOR UPDATE / FOR SHARE
	if firstIdx >= 0 {
		for i := firstIdx; i+1 < len(toks); i++ {
			if toks[i] == "for" && (toks[i+1] == "share" || toks[i+1] == "no" || toks[i+1] == "key") {
				detail := "检测到加锁读子句（FOR " + strings.ToUpper(toks[i+1]) + "）"
				rep.Checks = append(rep.Checks, Check{Label: "无加锁读", OK: false, Detail: detail})
				rep.Reason = detail
				return rep
			}
		}
	}
	rep.Checks = append(rep.Checks, Check{Label: "无加锁读", OK: true, Detail: "未出现 FOR UPDATE / FOR SHARE"})

	rep.Allowed = true
	rep.Reason = "校验通过：只读查询"
	return rep
}

// skeleton 去掉注释、字符串字面量、引用标识符，只保留可判读的代码骨架。
// 关键细节：MySQL 的 /*! ... */ 是可执行注释，内容会被服务器执行，
// 因此这里不能把它当注释丢掉，而是保留其内容参与后续判断。
func skeleton(s string) (string, error) {
	var b strings.Builder
	n := len(s)
	i := 0
	for i < n {
		c := s[i]
		switch {
		case c == '-' && i+1 < n && s[i+1] == '-':
			for i < n && s[i] != '\n' {
				i++
			}
		case c == '#':
			for i < n && s[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && s[i+1] == '*':
			if i+2 < n && s[i+2] == '!' { // MySQL 可执行注释，保留内容
				i += 3
				for i < n && s[i] >= '0' && s[i] <= '9' {
					i++
				}
				continue
			}
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return "", errUnclosedComment
			}
			i = i + 2 + end + 2
			b.WriteByte(' ')
		case c == '\'' || c == '"':
			quote := c
			i++
			closed := false
			for i < n {
				if s[i] == '\\' && quote == '\'' {
					i += 2
					continue
				}
				if s[i] == quote {
					if i+1 < n && s[i+1] == quote {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", errUnclosedString
			}
			b.WriteString(" '' ")
		case c == '`':
			i++
			for i < n && s[i] != '`' {
				i++
			}
			if i < n {
				i++
			}
			b.WriteString(" ident ")
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), nil
}

// tokenize 把骨架切成小写标识符与标点（仅保留 ; ( ) 三类标点）。
func tokenize(s string) []string {
	out := make([]string, 0, 64)
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '$' || r == '@':
			cur.WriteRune(unicode.ToLower(r))
		case r == ';' || r == '(' || r == ')':
			flush()
			out = append(out, string(r))
		default:
			flush()
		}
	}
	flush()
	return out
}

func dedupe(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
