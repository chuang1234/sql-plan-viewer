package store

// 这组用例需要一台真实的 MySQL 才会跑，通过环境变量开启：
//
//	PLANLENS_MYSQL_LIVE=127.0.0.1:3307/planlens_om
//	PLANLENS_MYSQL_USER=root
//	PLANLENS_MYSQL_PASS=
//	go test ./internal/store -run MySQL -v
//
// 目的很具体：MySQL 5.7 不支持 EXPLAIN ANALYZE（8.0.18 才有），
// 在真机上把"能跑就跑、跑不了就降级"这条路径走一遍，
// 而不是只靠版本号字符串的单元测试自我感觉良好。

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"sql-plan-viewer/internal/plan"
)

func mysqlLiveSession(t *testing.T) *Session {
	t.Helper()
	live := os.Getenv("PLANLENS_MYSQL_LIVE")
	if live == "" {
		t.Skip("未设置 PLANLENS_MYSQL_LIVE，跳过 MySQL 真机用例")
	}
	hostPort, db, ok := strings.Cut(live, "/")
	if !ok {
		t.Fatalf("PLANLENS_MYSQL_LIVE 应为 host:port/db，实际 %q", live)
	}
	host, portStr, _ := strings.Cut(hostPort, ":")
	port, _ := strconv.Atoi(portStr)
	user := os.Getenv("PLANLENS_MYSQL_USER")
	if user == "" {
		user = "root"
	}
	sess, err := Open(Config{
		Driver:   "mysql",
		Host:     host,
		Port:     port,
		User:     user,
		Password: os.Getenv("PLANLENS_MYSQL_PASS"),
		Database: db,
	})
	if err != nil {
		t.Fatalf("连接 MySQL 失败: %v", err)
	}
	return sess
}

// 统计计划树里"报了非零耗时"的节点数，用来证明实测真的测到了时间。
func countTimedNodes(n *plan.Node) (timed, total int) {
	if n == nil {
		return 0, 0
	}
	for _, c := range n.Children {
		t, all := countTimedNodes(c)
		timed += t
		total += all
	}
	total++
	if n.HasActual && n.ActualMs > 0 {
		timed++
	}
	return timed, total
}

// MySQL 8.0.18+：EXPLAIN ANALYZE 应该给到逐节点实际行数与耗时。
func TestMySQLLiveNodeLevel(t *testing.T) {
	sess := mysqlLiveSession(t)
	defer sess.Close()
	ctx := context.Background()

	info, err := sess.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.AnalyzeMode != "node" {
		t.Errorf("8.0.44 应报告逐节点实测能力，实际 analyzeMode=%q note=%q", info.AnalyzeMode, info.AnalyzeNote)
	}

	sqlText := "SELECT ORDER_ID, ORDER_AMOUNT FROM om_order WHERE ORDER_ID BETWEEN 1 AND 100"
	res, err := sess.Explain(ctx, sqlText, true)
	if err != nil {
		t.Fatalf("EXPLAIN ANALYZE 失败: %v", err)
	}
	if !res.Analyzed {
		t.Error("应标记为实测")
	}
	if res.ExecMs <= 0 {
		t.Errorf("总耗时应为正数，实际 %v（说明 actual time 没被解析出来）", res.ExecMs)
	}
	if res.Root == nil || len(res.Root.Children) == 0 {
		t.Fatal("计划树为空")
	}

	timed, total := countTimedNodes(res.Root)
	if timed == 0 {
		t.Error("没有任何节点报出非零耗时，实测等于没测")
	}

	var walk func(n *plan.Node, depth int)
	walk = func(n *plan.Node, depth int) {
		if n.HasActual && depth > 0 {
			t.Logf("%s%s 估算 %.0f → 实际 %.0f 自身耗时 %.3fms",
				strings.Repeat("  ", depth), n.Title, n.EstRows, n.ActualRows, n.ActualMs)
		}
		for _, c := range n.Children {
			walk(c, depth+1)
		}
	}
	walk(res.Root, 0)
	_ = total

	for _, c := range res.Root.Children {
		t.Logf("根子节点: %s 估算 %.0f → 实际 %.0f 自身耗时 %.3fms",
			c.Title, c.EstRows, c.ActualRows, c.ActualMs)
	}
	t.Logf("总耗时 %.3f ms，总行数 %.0f，报耗时的节点 %d/%d",
		res.ExecMs, res.Root.ActualRows, timed, total)
}

// 把版本伪造成 5.7，验证降级路径在真机上不报错、且真实行数对得上。
func TestMySQLLive57Fallback(t *testing.T) {
	sess := mysqlLiveSession(t)
	defer sess.Close()
	ctx := context.Background()

	sess.version = "5.7.17-log" // 用户线上就是这台

	if mode, note := sess.analyzeProfile(); mode != "total" {
		t.Errorf("5.7 应降级为 total，实际 %q", mode)
	} else if !strings.Contains(note, "8.0.18") {
		t.Errorf("降级说明应点明版本门槛，实际 %q", note)
	}

	// 精确 100 行的查询，用来核对降级后统计到的真实行数
	sqlText := "SELECT ORDER_ID, ORDER_AMOUNT FROM om_order WHERE ORDER_ID BETWEEN 1 AND 100"
	res, err := sess.Explain(ctx, sqlText, true)
	if err != nil {
		t.Fatalf("5.7 降级路径不应报错，实际: %v", err)
	}
	if !res.Analyzed {
		t.Error("降级后仍应标记为实测（真跑了一次）")
	}
	if res.Root == nil {
		t.Fatal("计划树为空")
	}
	if int(res.Root.ActualRows) != 100 {
		t.Errorf("真实返回行数应为 100，实际 %.0f", res.Root.ActualRows)
	}
	if res.ExplainSQL != "EXPLAIN FORMAT=JSON "+sqlText {
		t.Errorf("降级后应发 EXPLAIN FORMAT=JSON，实际 %q", res.ExplainSQL)
	}
	joined := strings.Join(res.Notes, " | ")
	if !strings.Contains(joined, "8.0.18") {
		t.Errorf("说明里应解释为什么拿不到逐节点行数，实际 %q", joined)
	}
	if !strings.Contains(joined, "100 行") {
		t.Errorf("说明里应给出真实返回行数，实际 %q", joined)
	}
	t.Logf("降级结果: execMs=%.1f notes=%s", res.ExecMs, joined)

	// 带 LIMIT 的查询，降级统计必须尊重 LIMIT
	res2, err := sess.Explain(ctx, "SELECT ORDER_ID FROM om_order ORDER BY ORDER_ID LIMIT 20", true)
	if err != nil {
		t.Fatalf("LIMIT 查询降级失败: %v", err)
	}
	if int(res2.Root.ActualRows) != 20 {
		t.Errorf("LIMIT 20 应只统计 20 行，实际 %.0f", res2.Root.ActualRows)
	}
}

// 三张表 + 视图都要能拿到建表语句（右键"复制表结构"依赖它）。
func TestMySQLLiveDDL(t *testing.T) {
	sess := mysqlLiveSession(t)
	defer sess.Close()
	ctx := context.Background()
	db := sess.cfg.Database

	for _, tbl := range []string{"om_order", "om_order_product", "om_order_line"} {
		d, err := sess.Detail(ctx, db, tbl)
		if err != nil {
			t.Fatalf("%s 读取失败: %v", tbl, err)
		}
		if !strings.Contains(d.DDL, "CREATE TABLE") {
			t.Errorf("%s 的建表语句缺失或异常: %q", tbl, truncate(d.DDL, 120))
		}
		if !strings.Contains(d.DDL, tbl) {
			t.Errorf("%s 的建表语句里没有表名", tbl)
		}
		if len(d.Columns) == 0 || len(d.Indexes) == 0 {
			t.Errorf("%s 的列或索引没读到: cols=%d idx=%d", tbl, len(d.Columns), len(d.Indexes))
		}
		t.Logf("%s: %d 列 / %d 索引 / DDL %d 字节", tbl, len(d.Columns), len(d.Indexes), len(d.DDL))
	}

	d, err := sess.Detail(ctx, db, "v_order_summary")
	if err != nil {
		t.Fatalf("视图读取失败: %v", err)
	}
	if !strings.Contains(strings.ToUpper(d.DDL), "VIEW") {
		t.Errorf("视图应拿到 CREATE VIEW，实际: %q", truncate(d.DDL, 200))
	}
	t.Logf("视图 DDL: %s", truncate(strings.ReplaceAll(d.DDL, "\n", " "), 160))
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
