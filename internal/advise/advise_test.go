package advise

import (
	"testing"

	"sql-plan-viewer/internal/plan"
)

func scan(title, sub string, est, actual float64) *plan.Node {
	n := &plan.Node{Title: title, Sub: sub, Kind: "scan"}
	n.EstRows = est
	n.ActualRows = actual
	n.HasActual = true
	n.Loops = 1
	n.RowRatio = rowRatio(est, actual)
	return n
}

func rowRatio(est, actual float64) float64 {
	if est <= 0 || actual <= 0 {
		return 0
	}
	return actual / est
}

func build(root *plan.Node) *plan.Result {
	r := &plan.Result{Root: root, Analyzed: true, ExecMs: 100, TotalCost: 1000}
	r.Finalize()
	return r
}

func hasItem(rep Report, id string) bool {
	for _, it := range rep.Items {
		if it.ID == id {
			return true
		}
	}
	return false
}

func TestRedundantJoinDetected(t *testing.T) {
	sql := `SELECT u.city, sum(o.amount) AS revenue
FROM orders o
JOIN users u ON u.id = o.user_id
JOIN products p ON p.id = o.product_id
WHERE o.status = 'paid'
GROUP BY u.city`
	root := scan("Seq Scan", "orders (o)", 1000, 1000)
	rep := Analyze(build(root), sql)

	if !hasItem(rep, "redundant-join") {
		t.Fatal("应当识别出 products 这个没被用到的 JOIN")
	}
	for _, it := range rep.Items {
		if it.ID == "redundant-join" && it.Table != "products" {
			t.Fatalf("误报了 %s，应该只报 products", it.Table)
		}
	}
	// 证据里必须给出真实连接列，不能靠猜 "_id" 后缀
	for _, it := range rep.Items {
		if it.ID == "redundant-join" && !contains(it.SQL, "y.id = x.product_id") {
			t.Fatalf("孤儿验证语句的连接列不对：%s", it.SQL)
		}
	}
}

func TestMainTableNotReported(t *testing.T) {
	// orders 是主表，count(*) 靠它出行数，不能被当成冗余
	sql := `SELECT u.city, count(*) AS n
FROM orders o JOIN users u ON u.id = o.user_id
GROUP BY u.city`
	root := scan("Seq Scan", "orders (o)", 1000, 1000)
	rep := Analyze(build(root), sql)
	if hasItem(rep, "redundant-join") {
		t.Fatal("主表不该被判成冗余 JOIN")
	}
}

func TestParallelPseudoDeviation(t *testing.T) {
	// 估算 5 万、实际 15 万，正好是 3 个进程——这是假的偏差
	gather := &plan.Node{
		Title:   "Gather",
		Kind:    "other",
		Details: []plan.KV{{K: "并行度", V: "2"}},
	}
	leaf := scan("Seq Scan", "users (u)", 50000, 150000)
	leaf.Loops = 3
	gather.Children = []*plan.Node{leaf}
	leaf.RowRatio = 3

	rep := Analyze(build(gather), "SELECT city FROM users")
	if !hasItem(rep, "parallel-pseudo-dev") {
		t.Fatalf("没识别出并行伪偏差，实际产出：%+v", rep.Items)
	}
}

func TestSmallResultNoise(t *testing.T) {
	agg := &plan.Node{Title: "Aggregate", Kind: "group", Cost: 900}
	agg.HasActual = true
	agg.ActualRows = 18
	agg.ActualMs = 1
	s := &plan.Node{Title: "Sort", Kind: "sort", Cost: 50}
	s.HasActual = true
	s.ActualRows = 18
	s.ActualMs = 0.04
	leaf := scan("Seq Scan", "orders (o)", 1000, 1000)
	leaf.ActualMs = 90

	s.Children = []*plan.Node{leaf}
	agg.Children = []*plan.Node{s}

	rep := Analyze(build(agg), "SELECT count(*) FROM orders")
	if !hasItem(rep, "small-result-noise") {
		t.Fatal("结果集只有 18 行时，应当提示排序/聚合的占比是噪声")
	}
}

func TestNoFalseAlarmOnCleanPlan(t *testing.T) {
	root := scan("Index Scan", "orders (o)", 100, 100)
	root.Title = "Index Scan"
	root.ActualMs = 5
	rep := Analyze(build(root), "SELECT id FROM orders WHERE id = 1")
	if !rep.OK {
		t.Fatalf("干净的计划不该给建议，实际：%+v", rep.Items)
	}
	if rep.Level != "ok" {
		t.Fatalf("无建议时总体级别应为 ok，实际 %s", rep.Level)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// 只有整条语句的实测行数（MySQL 5.7 降级路径）：偏差证据在根节点上，
// 不报出来会和树上的"估算偏差"标记自相矛盾。
func TestRuleTotalOnlyDeviation(t *testing.T) {
	root := &plan.Node{Kind: "query", Title: "查询块", HasActual: true, EstRows: 29422, ActualRows: 20}
	root.RowRatio = 20.0 / 29422
	child := &plan.Node{Kind: "scan", Title: "om_order", EstRows: 29422, HasActual: false}
	root.Children = []*plan.Node{child}

	rep := Analyze(build(root), "SELECT * FROM om_order WHERE state='S' LIMIT 20")
	if !hasItem(rep, "total_only_dev") {
		t.Fatalf("应报整条语句的偏差，实际：%+v", rep.Items)
	}
	if rep.Items[0].Level != LevelWarn {
		t.Fatalf("级别应为 warn，实际 %s", rep.Items[0].Level)
	}
}

// 有逐节点实测数据时不该再报这条，避免和 misestimate 重复。
func TestRuleTotalOnlySkipsNodeLevel(t *testing.T) {
	root := &plan.Node{Kind: "query", Title: "查询块", EstRows: 1000, ActualRows: 20}
	root.HasActual = true
	child := scan("Seq Scan on orders", "orders", 1000, 1)
	root.Children = []*plan.Node{child}

	rep := Analyze(build(root), "SELECT * FROM orders LIMIT 1")
	if hasItem(rep, "total_only_dev") {
		t.Fatalf("逐节点模式下不应报 total_only_dev：%+v", rep.Items)
	}
}
