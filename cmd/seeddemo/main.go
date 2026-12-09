// seeddemo 生成 PlanLens 的演示库：一张有 6 万订单的 SQLite 小库。
//
// 用法：
//
//	go run ./cmd/seeddemo -out ./demo.db
//
// 为什么不用 sqlite3 CLI：Windows 上大多没装。这个工具复用了项目本来就带的
// 纯 Go 驱动（modernc.org/sqlite），一条命令即可，不需要任何外部依赖。
package main

import (
	"database/sql"
	_ "embed"
	"flag"
	"fmt"
	"os"
	"strings"

	_ "modernc.org/sqlite"
)

//go:embed seed.sql
var seedSQL string

func main() {
	out := flag.String("out", "./demo.db", "输出文件路径")
	force := flag.Bool("force", false, "目标文件已存在时覆盖")
	flag.Parse()

	if _, err := os.Stat(*out); err == nil && !*force {
		fmt.Fprintf(os.Stderr, "%s 已存在。确认要重建请加 -force（会覆盖原文件）。\n", *out)
		os.Exit(1)
	}

	db, err := sql.Open("sqlite", *out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开数据库失败:", err)
		os.Exit(1)
	}
	defer db.Close()

	// 单连接：脚本里有 BEGIN/COMMIT，多连接会把事务拆散
	db.SetMaxOpenConns(1)

	stmts := splitStatements(seedSQL)
	for i, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			fmt.Fprintf(os.Stderr, "第 %d 条语句执行失败: %v\n%s\n", i+1, err, preview(stmt))
			os.Exit(1)
		}
	}

	fmt.Printf("演示库已生成: %s\n", *out)
	for _, t := range []string{"users", "products", "orders", "events"} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + t).Scan(&n); err != nil {
			fmt.Fprintf(os.Stderr, "统计 %s 失败: %v\n", t, err)
			continue
		}
		fmt.Printf("  %-9s %d 行\n", t, n)
	}
	if st, err := os.Stat(*out); err == nil {
		fmt.Printf("  文件大小  %.1f MB\n", float64(st.Size())/1024/1024)
	}
}

// splitStatements 按行尾的 ";" 切分脚本。
// 脚本是我们自己维护的，注释与字符串里都不会出现行尾分号，这样切最省事。
func splitStatements(script string) []string {
	var out []string
	var buf strings.Builder
	for _, line := range strings.Split(script, "\n") {
		buf.WriteString(line)
		buf.WriteString("\n")
		if strings.HasSuffix(strings.TrimSpace(line), ";") {
			if s := strings.TrimSpace(buf.String()); s != "" {
				out = append(out, s)
			}
			buf.Reset()
		}
	}
	if s := strings.TrimSpace(buf.String()); s != "" {
		out = append(out, s)
	}
	return out
}

func preview(stmt string) string {
	lines := strings.SplitN(stmt, "\n", 3)
	if len(lines) > 2 {
		lines = lines[:2]
	}
	s := strings.Join(lines, "\n")
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}
