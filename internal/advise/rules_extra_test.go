package advise

import (
	"testing"

	"sql-plan-viewer/internal/plan"
)

// timed 给节点补上"自身耗时"，让新规则能算出占比。
func timed(n *plan.Node, ms float64) *plan.Node {
	n.ActualMs = ms
	n.HasActual = true
	if n.Loops == 0 {
		n.Loops = 1
	}
	return n
}

func TestReadAmplificationDeepOffset(t *testing.T) {
	sql := `SELECT order_id, cust_name FROM om_order
WHERE state = 'S'
ORDER BY order_date DESC
LIMIT 20 OFFSET 100000`
	idx := timed(&plan.Node{Title: "Index Scan", Sub: "om_order (o)", Kind: "index"}, 117)
	idx.EstRows, idx.ActualRows = 622005, 100020
	root := timed(&plan.Node{Title: "Limit", Kind: "other", Children: []*plan.Node{idx}}, 2)
	root.EstRows, root.ActualRows = 20, 20

	rep := Analyze(build(root), sql)
	if !hasItem(rep, "read-amplification") {
		t.Fatalf("深分页读了 10 万行只返 20 行，应当报出；实际 items=%v", ids(rep))
	}
	it := find(rep, "read-amplification")
	if !contains(join(it.Evidence), "10.0万") {
		t.Fatalf("证据里要写实际读了多少行，实际：%v", it.Evidence)
	}
	if !contains(join(it.Evidence), "5001") {
		t.Fatalf("证据里要写放大倍数，实际：%v", it.Evidence)
	}
}

func TestReadAmplificationSkipsAggregate(t *testing.T) {
	sql := `SELECT count(*) FROM om_order WHERE state = 'S' LIMIT 1`
	idx := timed(&plan.Node{Title: "Seq Scan", Sub: "om_order", Kind: "scan"}, 300)
	idx.EstRows, idx.ActualRows = 1000000, 1000000
	root := timed(&plan.Node{Title: "Aggregate", Kind: "group", Children: []*plan.Node{idx}}, 1)
	root.ActualRows = 1

	if got := Analyze(build(root), sql); hasItem(got, "read-amplification") {
		t.Fatal("聚合类语句不该被当成深分页放大")
	}
}

func TestJoinProductOnSharedKey(t *testing.T) {
	sql := `SELECT l.warehouse_name, count(DISTINCT o.order_id), sum(p.order_amount)
FROM om_order o
JOIN om_order_line l ON l.order_id = o.order_id
JOIN om_order_product p ON p.order_id = o.order_id
WHERE o.order_date >= '2025-02-01'
GROUP BY 1`

	productScan := timed(&plan.Node{Title: "Index Scan", Sub: "om_order_product (p)", Kind: "index"}, 5323)
	productScan.EstRows, productScan.ActualRows = 725169, 550740
	lineScan := timed(&plan.Node{Title: "Seq Scan", Sub: "om_order_line (l)", Kind: "scan"}, 400)
	lineScan.EstRows, lineScan.ActualRows = 1875015, 1500000
	outer := timed(&plan.Node{Title: "Gather Merge", Kind: "other", Children: []*plan.Node{lineScan}}, 300)
	outer.EstRows, outer.ActualRows = 268234, 183580
	nl := timed(&plan.Node{
		Title: "Nested Loop", Sub: "Inner Join", Kind: "other",
		Children: []*plan.Node{outer, productScan},
	}, 223)
	nl.EstRows, nl.ActualRows = 725169, 550740
	root := timed(&plan.Node{Title: "Aggregate", Kind: "group", Children: []*plan.Node{nl}}, 10)

	rep := Analyze(build(root), sql)
	if !hasItem(rep, "join-product") {
		t.Fatalf("两张子表挂在同一主键上，应当报乘积放大；实际 items=%v", ids(rep))
	}
	it := find(rep, "join-product")
	ev := join(it.Evidence)
	if !contains(ev, "×3.0") {
		t.Fatalf("证据里要给出乘法倍数，实际：%v", it.Evidence)
	}
	if !contains(ev, "om_order_line") || !contains(ev, "om_order_product") {
		t.Fatalf("证据里要点名两张子表，实际：%v", it.Evidence)
	}
}

func TestJoinProductIgnoresSingleChild(t *testing.T) {
	sql := `SELECT o.order_id, l.warehouse_name
FROM om_order o JOIN om_order_line l ON l.order_id = o.order_id`
	root := scan("Seq Scan", "om_order (o)", 1000, 1000)
	if got := Analyze(build(root), sql); hasItem(got, "join-product") {
		t.Fatal("只有一张子表连接时不该报乘积放大")
	}
}

func TestSlowestNodeAntiJoin(t *testing.T) {
	sql := `SELECT count(*) FROM om_order o
LEFT JOIN om_order_line l ON l.order_id = o.order_id
WHERE l.order_id IS NULL`

	line := timed(&plan.Node{Title: "Seq Scan", Sub: "om_order_line (l)", Kind: "scan"}, 274)
	line.EstRows, line.ActualRows = 1875015, 1500000
	hash := timed(&plan.Node{Title: "Hash", Kind: "join", Children: []*plan.Node{line}}, 352)
	order := timed(&plan.Node{Title: "Index Only Scan", Sub: "om_order (o)", Kind: "index"}, 716)
	order.EstRows, order.ActualRows = 1250010, 999999
	anti := timed(&plan.Node{
		Title: "Hash Join", Sub: "Anti Join", Kind: "join",
		Children: []*plan.Node{order, hash},
	}, 778)
	anti.EstRows, anti.ActualRows = 304548, 0
	root := timed(&plan.Node{Title: "Aggregate", Kind: "group", Children: []*plan.Node{anti}}, 1)

	rep := Analyze(build(root), sql)
	if !hasItem(rep, "slowest-node") {
		t.Fatalf("各节点合计 2 秒、单节点占 37%%，应当给一条提示；实际 items=%v", ids(rep))
	}
	it := find(rep, "slowest-node")
	if !contains(it.Title, "一行都没有") {
		t.Fatalf("反连接场景标题要说清“结果 0 行”，实际：%s", it.Title)
	}
	if !contains(join(it.Evidence), "一条都没有") {
		t.Fatalf("证据里要点出反连接实际 0 行，实际：%v", it.Evidence)
	}
}

func TestSlowestNodeSilentOnFastPlan(t *testing.T) {
	sql := `SELECT 1 FROM om_order WHERE order_id = 1`
	leaf := timed(&plan.Node{Title: "Seq Scan", Sub: "om_order", Kind: "scan"}, 2)
	leaf.EstRows, leaf.ActualRows = 10, 12
	root := timed(&plan.Node{Title: "Limit", Kind: "other", Children: []*plan.Node{leaf}}, 1)
	root.ActualRows = 1

	if got := Analyze(build(root), sql); hasItem(got, "slowest-node") {
		t.Fatal("二十毫秒以内的小查询不该被点名")
	}
}

func ids(rep Report) []string {
	out := make([]string, 0, len(rep.Items))
	for _, it := range rep.Items {
		out = append(out, it.ID)
	}
	return out
}

func find(rep Report, id string) *Item {
	for i := range rep.Items {
		if rep.Items[i].ID == id {
			return &rep.Items[i]
		}
	}
	return &Item{}
}

func join(s []string) string {
	out := ""
	for _, v := range s {
		out += v + "\n"
	}
	return out
}

func TestMisestimateSilentUnderLimit(t *testing.T) {
	// 首页列表：估算 31 万、实际只取 20 行，这是 LIMIT 的语义，不是统计信息不准
	sql := `SELECT order_id FROM om_order
WHERE state = 'S' AND order_date >= '2025-01-01'
ORDER BY order_date DESC LIMIT 20`
	idx := timed(&plan.Node{Title: "Index Scan", Sub: "om_order · idx_oo_order_date", Kind: "index"}, 3)
	idx.EstRows, idx.ActualRows = 310000, 20
	root := timed(&plan.Node{Title: "Limit", Kind: "other", Children: []*plan.Node{idx}}, 1)
	root.EstRows, root.ActualRows = 20, 20

	rep := Analyze(build(root), sql)
	if hasItem(rep, "misestimate") {
		t.Fatalf("LIMIT 截断不该被报成高估；实际 items=%v", ids(rep))
	}
}

func TestSlowestNodeYieldsToRealProblems(t *testing.T) {
	// 已经有两处实实在在的问题时，"时间花在哪"的提示不再补刀
	line := timed(&plan.Node{Title: "Seq Scan", Sub: "om_order_line (l)", Kind: "scan"}, 900)
	line.EstRows, line.ActualRows = 2500000, 1500000
	hash := timed(&plan.Node{Title: "Hash", Kind: "join", Children: []*plan.Node{line}}, 100)
	order := timed(&plan.Node{Title: "Index Only Scan", Sub: "om_order (o)", Kind: "index"}, 50)
	order.EstRows, order.ActualRows = 1000000, 999999
	anti := timed(&plan.Node{
		Title: "Hash Join", Sub: "Anti Join", Kind: "join",
		Children: []*plan.Node{order, hash},
	}, 800)
	anti.EstRows, anti.ActualRows = 304548, 0

	// 直接造两份 warn，模拟"已经报出两个问题"的局面
	fake := Report{Items: []Item{
		{ID: "a", Level: LevelWarn},
		{ID: "b", Level: LevelWarn},
	}}
	if got := ruleSlowestNode(build(anti), flattenNodesForTest(anti), fake.Items); len(got) != 0 {
		t.Fatalf("已经有两条 warn 时不该再补时间占比提示，实际：%v", got)
	}
}

func flattenNodesForTest(root *plan.Node) []*plan.Node {
	var out []*plan.Node
	var walk func(*plan.Node)
	walk = func(n *plan.Node) {
		out = append(out, n)
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	return out
}

func TestJoinProductFallsBackToEstimates(t *testing.T) {
	// SQLite 这类只能给估算计划的库：倍数改用估算行数说话，不能空着
	sql := `SELECT l.warehouse_name, sum(p.order_amount)
FROM om_order o
JOIN om_order_line l ON l.order_id = o.order_id
JOIN om_order_product p ON p.order_id = o.order_id
GROUP BY 1`

	oScan := &plan.Node{Title: "SCAN", Sub: "om_order (o)", Kind: "scan"}
	oScan.EstRows = 36579
	lScan := &plan.Node{Title: "SEARCH", Sub: "om_order_line (l)", Kind: "index"}
	lScan.EstRows = 1.5
	inner := &plan.Node{Title: "Nested Loop", Sub: "Inner Join", Kind: "join",
		Children: []*plan.Node{oScan, lScan}}
	inner.EstRows = 55074
	pScan := &plan.Node{Title: "SEARCH", Sub: "om_order_product (p)", Kind: "index"}
	pScan.EstRows = 3
	outerNL := &plan.Node{Title: "Nested Loop", Sub: "Inner Join", Kind: "join",
		Children: []*plan.Node{inner, pScan}}
	outerNL.EstRows = 165222
	root := &plan.Node{Title: "query", Kind: "query", Children: []*plan.Node{outerNL}}
	res := &plan.Result{Root: root, TotalCost: 1000}
	res.Finalize()

	rep := Analyze(res, sql)
	if !hasItem(rep, "join-product") {
		t.Fatalf("即使没有实测数据也该报乘积，实际 items=%v", ids(rep))
	}
	ev := join(find(rep, "join-product").Evidence)
	if !contains(ev, "估算") || !contains(ev, "×3.0") {
		t.Fatalf("没有实测时证据要标明估算并给出倍数，实际：%s", ev)
	}
}
