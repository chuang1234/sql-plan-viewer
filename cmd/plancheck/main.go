// plancheck 用真实数据库端到端验证：连接 → 读元数据 → 取执行计划 → 归一化 → 诊断。
// 用法：go run ./cmd/plancheck <dbpath|pg://host:port/db> "<SQL>" [-a]
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"

	"sql-plan-viewer/internal/advise"
	"sql-plan-viewer/internal/guard"
	"sql-plan-viewer/internal/plan"
	"sql-plan-viewer/internal/store"
)

// parseTarget 支持本地 SQLite 文件，也支持
// pg://host:port/db 形式的 PostgreSQL 与 mysql://user:pass@host:port/db 形式的 MySQL。
func parseTarget(target string) (store.Config, error) {
	if strings.HasPrefix(target, "pg://") || strings.HasPrefix(target, "postgres://") {
		u, err := url.Parse(target)
		if err != nil {
			return store.Config{}, err
		}
		port := 5432
		if p := u.Port(); p != "" {
			fmt.Sscanf(p, "%d", &port)
		}
		user := "postgres"
		if u.User != nil && u.User.Username() != "" {
			user = u.User.Username()
		}
		return store.Config{
			Driver:   "postgres",
			Host:     u.Hostname(),
			Port:     port,
			User:     user,
			Database: strings.TrimPrefix(u.Path, "/"),
		}, nil
	}
	if strings.HasPrefix(target, "mysql://") {
		u, err := url.Parse(target)
		if err != nil {
			return store.Config{}, err
		}
		port := 3306
		if p := u.Port(); p != "" {
			fmt.Sscanf(p, "%d", &port)
		}
		user := "root"
		pass := ""
		if u.User != nil {
			user = u.User.Username()
			pass, _ = u.User.Password()
		}
		return store.Config{
			Driver:   "mysql",
			Host:     u.Hostname(),
			Port:     port,
			User:     user,
			Password: pass,
			Database: strings.TrimPrefix(u.Path, "/"),
		}, nil
	}
	return store.Config{Driver: "sqlite", File: target}, nil
}

func main() {
	if len(os.Args) < 3 {
		fmt.Println("usage: plancheck <dbpath|pg://host:port/db> \"<sql>\" [-a]")
		os.Exit(2)
	}
	target, sqlText := os.Args[1], os.Args[2]
	analyze := len(os.Args) > 3 && os.Args[3] == "-a"
	ctx := context.Background()

	cfg, err := parseTarget(target)
	if err != nil {
		fmt.Println("bad target:", err)
		os.Exit(2)
	}
	sess, err := store.Open(cfg)
	if err != nil {
		fmt.Println("connect failed:", err)
		os.Exit(1)
	}
	defer sess.Close()

	info, err := sess.Info(ctx)
	if err != nil {
		fmt.Println("info failed:", err)
		os.Exit(1)
	}
	fmt.Printf("已连接 %s  db=%s  endpoint=%s  readOnly=%v\n\n", info.Driver, info.Database, info.Endpoint, info.ReadOnly)

	schema := "main"
	switch info.Driver {
	case "postgres":
		schema = "public"
	case "mysql":
		schema = info.Database
	}
	tables, err := sess.Tables(ctx, schema)
	if err != nil {
		fmt.Println("read tables failed:", err)
		os.Exit(1)
	}
	fmt.Println("对象浏览器:")
	for _, t := range tables {
		fmt.Printf("  - %-10s rows≈%d\n", t.Name, t.Rows)
		d, err := sess.Detail(ctx, schema, t.Name)
		if err != nil {
			continue
		}
		cols := make([]string, 0, len(d.Columns))
		for _, c := range d.Columns {
			cols = append(cols, c.Name+":"+c.Type)
		}
		idx := make([]string, 0, len(d.Indexes))
		for _, i := range d.Indexes {
			idx = append(idx, i.Name)
		}
		fmt.Printf("      columns: %s\n", strings.Join(cols, ", "))
		if len(idx) > 0 {
			fmt.Printf("      indexes: %s\n", strings.Join(idx, ", "))
		}
	}

	fmt.Println("\n只读校验:")
	rep := guard.Inspect(sqlText)
	fmt.Printf("  allowed=%v statement=%q reason=%q\n", rep.Allowed, rep.Statement, rep.Reason)
	if !rep.Allowed {
		os.Exit(1)
	}

	res, err := sess.Explain(ctx, sqlText, analyze)
	if err != nil {
		fmt.Println("explain failed:", err)
		os.Exit(1)
	}
	fmt.Printf("\nEXPLAIN 语句: %s\nanalyzed=%v execMs=%.2f 耗时: %d ms\n计划树:\n", res.ExplainSQL, res.Analyzed, res.ExecMs, res.ElapsedMs)
	var walk func(n *plan.Node)
	walk = func(n *plan.Node) {
		pad := strings.Repeat("  ", n.Depth)
		fmt.Printf("%s- [%s] %s", pad, n.Kind, n.Title)
		if n.Sub != "" {
			fmt.Printf("  (%s)", n.Sub)
		}
		if n.HasActual {
			fmt.Printf("  估算 %s → 实际 %s 自身耗时 %.2fms", formatNum(n.EstRows), formatNum(n.ActualRows), n.ActualMs)
		}
		fmt.Println()
		for _, c := range n.Children {
			walk(c)
		}
	}
	if res.Root != nil {
		walk(res.Root)
	}
	for _, n := range res.Notes {
		fmt.Println("说明:", n)
	}

	adv := advise.Analyze(res, sqlText)

	// 设置 PLANCHECK_JSON 时把计划和诊断一起导出，供离线渲染界面用。
	if out := os.Getenv("PLANCHECK_JSON"); out != "" {
		payload := map[string]any{
			"result": res,
			"advice": adv,
			"sql":    sqlText,
			"report": guard.Inspect(sqlText),
		}
		b, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			fmt.Println("marshal failed:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(out, b, 0o644); err != nil {
			fmt.Println("write failed:", err)
			os.Exit(1)
		}
		fmt.Println("已导出:", out)
		return
	}

	fmt.Printf("\n=== 诊断（总体：%s）===\n%s\n", adv.Level, adv.Verdict)
	for i, it := range adv.Items {
		fmt.Printf("\n[%d] (%s) %s\n", i+1, it.Level, it.Title)
		fmt.Printf("    为什么：%s\n", it.Why)
		for _, e := range it.Evidence {
			fmt.Printf("    证据：%s\n", e)
		}
		fmt.Printf("    怎么改：%s\n", it.Fix)
		if it.SQL != "" {
			fmt.Printf("    SQL：\n")
			for _, line := range strings.Split(it.SQL, "\n") {
				fmt.Printf("      %s\n", line)
			}
		}
	}

	fmt.Println("\n只读防线自检（语句层）:")
	for _, bad := range []string{"DELETE FROM orders", "UPDATE users SET city='x'", "DROP TABLE users", "INSERT INTO users(name) VALUES('x')"} {
		fmt.Printf("  %-34s allowed=%v\n", bad, guard.Inspect(bad).Allowed)
	}
	fmt.Println("只读防线自检（数据库层，绕过 guard 直接执行）:")
	if _, err := sess.DB().ExecContext(ctx, "INSERT INTO users(name) VALUES('x')"); err != nil {
		fmt.Printf("  被数据库拒绝 -> %v\n", err)
	} else {
		fmt.Println("  竟然执行成功（不应发生）")
	}
}

func formatNum(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%.1f", v)
}
