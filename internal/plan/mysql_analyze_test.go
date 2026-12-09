package plan

import (
	"strings"
	"testing"
)

// MySQL 8.0.18+ 的 EXPLAIN ANALYZE 真实输出形态（TREE 文本，4 空格缩进）。
const sampleMySQLAnalyze = `-> Nested loop inner join  (cost=1.40 rows=1) (actual time=0.052..0.056 rows=1 loops=1)
    -> Filter: (o.status = 'paid')  (cost=6010.55 rows=19) (actual time=0.043..31.200 rows=20183 loops=1)
        -> Table scan on o  (cost=6010.55 rows=60000) (actual time=0.038..24.100 rows=60000 loops=1)
    -> Single-row index lookup on u using PRIMARY (id=o.user_id)  (cost=0.25 rows=1) (actual time=0.006..0.006 rows=1 loops=1)
`

func TestFromMySQLAnalyzeTree(t *testing.T) {
	res, err := FromMySQLAnalyze(sampleMySQLAnalyze)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !res.Analyzed {
		t.Error("应标记为含实测数据")
	}
	if res.Root == nil || len(res.Root.Children) != 1 {
		t.Fatalf("根节点子节点数异常")
	}

	join := res.Root.Children[0]
	if !strings.Contains(join.Title, "Nested loop") {
		t.Errorf("根节点标题异常: %s", join.Title)
	}
	if len(join.Children) != 2 {
		t.Fatalf("join 应有两个子节点，实际 %d", len(join.Children))
	}

	filter := join.Children[0]
	if filter.ActualRows != 20183 {
		t.Errorf("Filter 实际行数应为 20183，实际 %v", filter.ActualRows)
	}
	if filter.EstRows != 19 {
		t.Errorf("Filter 估算行数应为 19，实际 %v", filter.EstRows)
	}
	// 20183 / 19 ≈ 1062，属于严重低估
	if filter.RowRatio < 1000 || filter.RowRatio > 1100 {
		t.Errorf("偏差倍数异常: %v", filter.RowRatio)
	}

	scan := join.Children[0].Children[0]
	if scan.ActualRows != 60000 {
		t.Errorf("Table scan 实际行数应为 60000，实际 %v", scan.ActualRows)
	}
	if scan.Kind != "scan" {
		t.Errorf("Table scan 节点类型应为 scan，实际 %s", scan.Kind)
	}

	lookup := join.Children[1]
	if lookup.Kind != "index" {
		t.Errorf("索引查找节点类型应为 index，实际 %s", lookup.Kind)
	}

	// 自身耗时：父节点累计 >= 任意子节点自身耗时，且都不为负
	if join.ActualMs < 0 || scan.ActualMs < 0 {
		t.Error("自身耗时不应为负")
	}
	if scan.ActualMs > 1000 {
		t.Errorf("Table scan 自身耗时不合理: %v ms", scan.ActualMs)
	}
}

func TestFromMySQLAnalyzeNestedIndent(t *testing.T) {
	// 2 空格缩进 + 带 Sort 节点
	raw := `-> Sort: o.amount DESC  (cost=7000.00 rows=60000) (actual time=40.0..42.0 rows=100 loops=1)
  -> Filter: (o.user_id = 1)  (cost=6010.55 rows=12) (actual time=0.04..30.0 rows=24 loops=1)
    -> Table scan on o  (cost=6010.55 rows=60000) (actual time=0.03..22.0 rows=60000 loops=1)
`
	res, err := FromMySQLAnalyze(raw)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	sortNode := res.Root.Children[0]
	if sortNode.Kind != "sort" {
		t.Errorf("Sort 节点类型应为 sort，实际 %s", sortNode.Kind)
	}
	if len(sortNode.Children) != 1 {
		t.Fatalf("Sort 应有一个子节点，实际 %d", len(sortNode.Children))
	}
	inner := sortNode.Children[0]
	if inner.ActualRows != 24 || inner.EstRows != 12 {
		t.Errorf("内层 Filter 行数异常: est=%v actual=%v", inner.EstRows, inner.ActualRows)
	}
}

func TestFromMySQLAnalyzeGarbage(t *testing.T) {
	if _, err := FromMySQLAnalyze("这不是执行计划"); err == nil {
		t.Error("无效输入应报错")
	}
}

func TestRatioLabel(t *testing.T) {
	cases := []struct {
		ratio float64
		want  string
	}{
		{1.0, "低估 1.0×"},
		{12.5, "低估 12×"},
		{0.05, "高估 20×"},
		{0, "-"},
	}
	for _, c := range cases {
		if got := ratioLabel(c.ratio); got != c.want {
			t.Errorf("ratioLabel(%v) = %q，期望 %q", c.ratio, got, c.want)
		}
	}
}

// PG 的 Actual Rows 是 per-loop 值，必须乘 loops 才能和估算对齐。
func TestPostgresActualRowsMultipliedByLoops(t *testing.T) {
	doc := []any{map[string]any{
		"Plan": map[string]any{
			"Node Type":         "Nested Loop",
			"Total Cost":        100.0,
			"Plan Rows":         10.0,
			"Actual Total Time": 5.0,
			"Actual Rows":       2.0,
			"Actual Loops":      50.0,
			"Plans": []any{
				map[string]any{
					"Node Type":         "Seq Scan",
					"Relation Name":     "orders",
					"Total Cost":        50.0,
					"Plan Rows":         1000.0,
					"Actual Total Time": 3.0,
					"Actual Rows":       1000.0,
					"Actual Loops":      1.0,
				},
			},
		},
		"Execution Time": 5.2,
	}}

	res, err := FromPostgres(doc)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !res.Analyzed {
		t.Error("应标记为含实测数据")
	}
	root := res.Root
	if root.ActualRows != 100 {
		t.Errorf("根节点实际行数应为 2×50=100，实际 %v", root.ActualRows)
	}
	if root.Loops != 50 {
		t.Errorf("循环次数应为 50，实际 %v", root.Loops)
	}
	if res.ExecMs != 5.2 {
		t.Errorf("执行耗时应为 5.2，实际 %v", res.ExecMs)
	}
	child := root.Children[0]
	if child.ActualRows != 1000 {
		t.Errorf("子节点实际行数应为 1000，实际 %v", child.ActualRows)
	}
	if root.ActualMs < 0 {
		t.Error("根节点自身耗时不应为负")
	}
}
