// Package advise 在执行计划之上做一层"读得懂"的诊断。
//
// 它不重新解释计划长什么样（那是界面的事），只回答三个问题：
// 这条查询有没有问题、问题出在哪、具体怎么改。
//
// 所有结论都必须挂得住证据：每条建议都带实测数字或计划里的原始字段，
// 宁可少说一条，也不给没有依据的建议。
package advise

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"sql-plan-viewer/internal/plan"
)

// Level 表示一条建议的紧急程度。
type Level string

const (
	LevelBlock Level = "block" // 必须改：有明确浪费，或有正确性风险
	LevelWarn  Level = "warn"  // 建议改：改完有明显收益
	LevelTip   Level = "tip"   // 提示：帮你别误读这些数字
)

var levelWeight = map[Level]int{LevelBlock: 0, LevelWarn: 1, LevelTip: 2}

// Item 是一条诊断结论。
type Item struct {
	ID       string   `json:"id"`
	Level    Level    `json:"level"`
	Title    string   `json:"title"`
	Why      string   `json:"why"`
	Evidence []string `json:"evidence"`
	Fix      string   `json:"fix"`
	SQL      string   `json:"sql"`
	NodeID   string   `json:"nodeId"`
	Table    string   `json:"table"`
}

// Stats 是给界面顶部用的几个数字。
type Stats struct {
	Nodes       int     `json:"nodes"`
	SeqScans    int     `json:"seqScans"`
	DiskSorts   int     `json:"diskSorts"`
	MaxDevRatio float64 `json:"maxDevRatio"`
	MaxDevNode  string  `json:"maxDevNode"`
	ExecMs      float64 `json:"execMs"`
	Analyzed    bool    `json:"analyzed"`
}

// Report 是一次诊断的完整产物。
type Report struct {
	Verdict string `json:"verdict"`
	Level   Level  `json:"level"`
	Items   []Item `json:"items"`
	Stats   Stats  `json:"stats"`
	OK      bool   `json:"ok"` // 一条问题都没有
}

// Analyze 是唯一入口：给它计划和 SQL 原文，拿回一份诊断。
func Analyze(res *plan.Result, sqlText string) Report {
	rep := Report{}
	if res == nil || res.Root == nil {
		rep.Verdict = "没有可分析的执行计划。"
		rep.OK = true
		return rep
	}

	nodes, parents := flatten(res.Root)
	rep.Stats = collectStats(res, nodes)

	var items []Item
	pseudo := map[*plan.Node]bool{}

	items = append(items, ruleRedundantJoin(sqlText, nodes)...)
	items = append(items, ruleSeqScan(res, sqlText, nodes)...)

	pseudoItems, pseudoSet := ruleParallelPseudo(nodes, parents)
	for k := range pseudoSet {
		pseudo[k] = true
	}
	items = append(items, pseudoItems...)

	items = append(items, ruleDiskSort(nodes)...)
	topLimit := strings.Contains(res.Root.Title, "Limit") || strings.Contains(res.Root.Sub, "Limit")
	items = append(items, ruleMisestimate(nodes, pseudo, topLimit)...)
	items = append(items, ruleTotalOnlyDeviation(res, nodes)...)
	items = append(items, ruleReadAmplification(res, sqlText, nodes)...)
	items = append(items, ruleJoinProduct(sqlText, res, nodes)...)
	items = append(items, ruleNestedLoop(res, nodes)...)
	items = append(items, ruleSmallResult(res, nodes)...)
	// 兜底放在最后：它要知道前面有没有结论已经指向同一个节点
	items = append(items, ruleSlowestNode(res, nodes, items)...)

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Level != items[j].Level {
			return levelWeight[items[i].Level] < levelWeight[items[j].Level]
		}
		return items[i].ID < items[j].ID
	})

	rep.Items = items
	rep.OK = len(items) == 0
	rep.Level = "ok"
	if len(items) > 0 {
		rep.Level = items[0].Level
	}
	rep.Verdict = verdictOf(items)
	return rep
}

func verdictOf(items []Item) string {
	var block, warn, tip int
	for _, it := range items {
		switch it.Level {
		case LevelBlock:
			block++
		case LevelWarn:
			warn++
		case LevelTip:
			tip++
		}
	}
	switch {
	case block > 0 && warn > 0:
		return fmt.Sprintf("发现 %d 个必须处理的问题，另有 %d 处可以优化。", block, warn)
	case block > 0:
		return fmt.Sprintf("发现 %d 个必须处理的问题，改完收益最直接。", block)
	case warn > 0:
		return fmt.Sprintf("查询能跑，但有 %d 处可以优化。", warn)
	case tip > 0:
		return fmt.Sprintf("执行计划基本健康，附 %d 条读图提示。", tip)
	}
	return "没有发现明显问题。"
}

// ---------- 树遍历 ----------

func flatten(root *plan.Node) ([]*plan.Node, map[*plan.Node]*plan.Node) {
	var nodes []*plan.Node
	parents := map[*plan.Node]*plan.Node{}
	var walk func(n *plan.Node, p *plan.Node)
	walk = func(n *plan.Node, p *plan.Node) {
		if n == nil {
			return
		}
		nodes = append(nodes, n)
		parents[n] = p
		for _, c := range n.Children {
			walk(c, n)
		}
	}
	walk(root, nil)
	return nodes, parents
}

func collectStats(res *plan.Result, nodes []*plan.Node) Stats {
	st := Stats{
		Nodes:    len(nodes),
		ExecMs:   res.ExecMs,
		Analyzed: res.Analyzed,
	}
	if st.ExecMs <= 0 {
		st.ExecMs = float64(res.ElapsedMs)
	}
	bestRatio := 0.0
	for _, n := range nodes {
		if strings.Contains(n.Title, "Seq Scan") {
			st.SeqScans++
		}
		if len(n.Flags) > 0 {
			for _, f := range n.Flags {
				if f == "磁盘排序" {
					st.DiskSorts++
				}
			}
		}
		if n.HasActual && n.EstRows > 0 && n.ActualRows > 0 {
			dev := math.Abs(math.Log10(n.ActualRows / n.EstRows))
			if dev > bestRatio {
				bestRatio = dev
				st.MaxDevRatio = n.RowRatio
				st.MaxDevNode = n.Title
			}
		}
	}
	return st
}

// ---------- 工具 ----------

func detail(n *plan.Node, key string) string {
	for _, kv := range n.Details {
		if kv.K == key {
			return kv.V
		}
	}
	return ""
}

func detailContain(n *plan.Node, sub string) string {
	for _, kv := range n.Details {
		if strings.Contains(kv.K, sub) {
			return kv.V
		}
	}
	return ""
}

func numOf(s string) float64 {
	var f float64
	_, err := fmt.Sscanf(strings.TrimSpace(s), "%g", &f)
	if err != nil {
		return 0
	}
	return f
}

func fmtNum(v float64) string {
	switch {
	case v >= 1e8:
		return fmt.Sprintf("%.1f亿", v/1e8)
	case v >= 1e4:
		return fmt.Sprintf("%.1f万", v/1e4)
	case v == math.Trunc(v):
		return fmt.Sprintf("%.0f", v)
	default:
		return fmt.Sprintf("%.1f", v)
	}
}

// tableOf 从节点的 Sub（形如 "orders o" 或 "orders (o)"）里取表名。
func tableOf(n *plan.Node) string {
	s := strings.TrimSpace(n.Sub)
	if s == "" {
		return ""
	}
	// 去掉 " · 索引名" 之类的后缀
	if i := strings.Index(s, " ·"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, " ("); i >= 0 {
		s = s[:i]
	}
	if fields := strings.Fields(s); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

func findScan(nodes []*plan.Node, table string) *plan.Node {
	if table == "" {
		return nil
	}
	lt := strings.ToLower(table)
	for _, n := range nodes {
		if strings.Contains(strings.ToLower(n.Sub), lt) {
			return n
		}
	}
	return nil
}

func pct(v float64) string {
	return fmt.Sprintf("%.0f%%", v*100)
}

// subtreeMs 返回整棵子树的耗时。父节点的 ActualMs 已经扣掉了子节点，
// 所以直接累加不会重复计算。
func subtreeMs(n *plan.Node) float64 {
	s := n.ActualMs
	for _, c := range n.Children {
		s += subtreeMs(c)
	}
	return s
}

// ---------- R1：没被用到的 JOIN ----------

func ruleRedundantJoin(sqlText string, nodes []*plan.Node) []Item {
	refs := parseTables(sqlText)
	if len(refs) < 2 {
		return nil
	}
	text := projectedText(sqlText)
	usage := columnsByAlias(sqlText)
	var items []Item

	for i, r := range refs {
		if i == 0 {
			continue // 主表决定了查询的行来源，删掉它查询就不成立了
		}
		if r.Alias == "" {
			continue // 没有别名就无法可靠判断引用，直接放过
		}
		if refCount(text, r.Alias) > 0 {
			continue
		}
		if r.Kind == "RIGHT JOIN" || r.Kind == "FULL JOIN" {
			continue // 右/全连接即使不引用也会改变行数
		}

		table := baseName(r.Table)
		node := findScan(nodes, table)

		ev := []string{
			fmt.Sprintf("表 %s 的列在 SELECT / WHERE / GROUP BY / HAVING / ORDER BY 里一次都没出现", table),
			fmt.Sprintf("它只出现在 JOIN 条件和 FROM 子句里（别名 %s）", r.Alias),
		}
		if cols := usage[r.Alias]; len(cols) == 0 {
			ev = append(ev, "该别名下被引用的列：0 个")
		}
		if node != nil && node.HasActual {
			ev = append(ev, fmt.Sprintf("计划里它真实扫描了 %s行，全部喂给连接，然后一列都不用", fmtNum(node.ActualRows)))
		}

		fix := "把 JOIN 删掉。它不参与任何输出、过滤和排序，唯一的作用是让数据库多做一次连接。"
		sqlOut := ""
		if r.Kind == "JOIN" || r.Kind == "CROSS JOIN" {
			fix += "注意：INNER JOIN 有过滤作用——如果表里存在对不上的孤儿行，删掉后结果会变多。先跑下面这条验证，返回 0 才能安全删。"
			if other := otherRef(refs, r); other != "" {
				own, their, ok := joinColumns(sqlText, r.Alias)
				if !ok {
					own, their = "<主键>", "<外键>"
				}
				sqlOut = fmt.Sprintf(
					"-- 先验证：有多少行对不上？返回 0 才能安全删除这个 JOIN\nSELECT count(*) AS orphans\nFROM %s x\nLEFT JOIN %s y ON y.%s = x.%s\nWHERE y.%s IS NULL;",
					other, r.Table, own, their, own)
			}
		} else {
			fix += "LEFT JOIN 不增不减行数（除非后面用它的列判空），没被引用时删掉完全等价。"
		}

		id := ""
		if node != nil {
			id = node.ID
		}
		items = append(items, Item{
			ID:       "redundant-join",
			Level:    LevelBlock,
			Title:    fmt.Sprintf("%s 这个 JOIN 完全没用上", table),
			Why:      "查询里连了这张表，但它的列一个都没出现在结果、条件或排序里。数据库仍然要为它建哈希表或逐行探测，这部分开销是纯浪费；更糟的是，它会让覆盖索引失效——多需要一个列，就可能从“不回表”退化成“必须回表”。",
			Evidence: ev,
			Fix:      fix,
			SQL:      sqlOut,
			NodeID:   id,
			Table:    table,
		})
	}
	return items
}

// otherRef 返回除目标表以外最先出现的那张表，用于拼孤儿验证语句。
func otherRef(refs []tableRef, target tableRef) string {
	for _, r := range refs {
		if r.Table != target.Table {
			return r.Table
		}
	}
	return ""
}

// ---------- R2：大表全表扫 ----------

func ruleSeqScan(res *plan.Result, sqlText string, nodes []*plan.Node) []Item {
	var items []Item

	for _, n := range nodes {
		if !strings.Contains(n.Title, "Seq Scan") {
			continue
		}
		table := tableOf(n)
		if table == "" {
			continue
		}
		if !n.HasActual {
			continue
		}
		removed := numOf(detail(n, "过滤器移除行数"))
		if removed <= 0 {
			continue // 没有过滤条件，全表扫是唯一选择
		}
		loops := n.Loops
		if loops < 1 {
			loops = 1
		}
		scanned := n.ActualRows + removed*loops
		if scanned < 50000 {
			continue
		}
		keep := n.ActualRows / scanned
		if keep >= 0.35 {
			continue // 命中比例高，走全表扫本来就划算
		}

		cols := filterColumns(detail(n, "过滤条件"))
		idxName := "idx_" + baseName(table) + "_" + strings.Join(cols, "_")
		var ddl string
		if len(cols) > 0 {
			ddl = fmt.Sprintf("CREATE INDEX %s ON %s(%s);", idxName, table, strings.Join(cols, ", "))
		} else {
			ddl = fmt.Sprintf("-- 按实际过滤列补全\nCREATE INDEX idx_%s ON %s(<过滤列>);", baseName(table), table)
		}

		fix := fmt.Sprintf("给过滤条件建索引，让数据库只读命中的那部分数据，而不是整表过一遍。这条查询筛选后只剩 %s，顺序扫描把另外 %s 行白白读了一遍。",
			pct(keep), pct(1-keep))
		if extra := coverColumns(sqlText, table, cols); len(extra) > 0 {
			fix += "如果 SELECT 里还用到这几列（" + strings.Join(extra, "、") + "），把它们放进 INCLUDE 做成覆盖索引，可以连回表都省掉——判断标准是计划里出现 Heap Fetches: 0。"
			if len(cols) > 0 {
				ddl = fmt.Sprintf("CREATE INDEX %s ON %s(%s) INCLUDE (%s);",
					idxName, table, strings.Join(cols, ", "), strings.Join(extra, ", "))
			}
		}

		items = append(items, Item{
			ID:    "seq-scan",
			Level: LevelWarn,
			Title: fmt.Sprintf("%s 顺序扫了 %s行，只留下 %s行", baseName(table), fmtNum(scanned), fmtNum(n.ActualRows)),
			Why:   "全表扫描的工作量跟表的总行数成正比，跟你要的数据量无关。当过滤条件只留下很小一部分时，这份开销几乎全是白做的。",
			Evidence: []string{
				fmt.Sprintf("扫描 %s行，被过滤条件丢掉 %s行，最终保留 %s行（%s）",
					fmtNum(scanned), fmtNum(removed*loops), fmtNum(n.ActualRows), pct(keep)),
				"过滤条件：" + strOr(detail(n, "过滤条件"), "(空)"),
			},
			Fix:    fix,
			SQL:    ddl,
			NodeID: n.ID,
			Table:  baseName(table),
		})
	}
	return items
}

// coverColumns 找出该表在这次查询里被 SELECT/GROUP BY 用到、但不在过滤列里的列。
func coverColumns(sqlText, table string, filterCols []string) []string {
	usage := columnsByAlias(sqlText)
	// 别名可能和表名不同，两种都收
	cand := append([]string{}, usage[strings.ToLower(baseName(table))]...)
	for alias, cols := range usage {
		if strings.EqualFold(alias, baseName(table)) {
			cand = append(cand, cols...)
		}
	}
	inFilter := map[string]bool{}
	for _, c := range filterCols {
		inFilter[c] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range cand {
		if c == "*" || inFilter[c] || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

func strOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// ---------- R3：并行造成的假偏差 ----------

func ruleParallelPseudo(nodes []*plan.Node, parents map[*plan.Node]*plan.Node) ([]Item, map[*plan.Node]bool) {
	set := map[*plan.Node]bool{}
	var items []Item

	for _, n := range nodes {
		if !n.HasActual || n.EstRows <= 0 || n.ActualRows <= 0 {
			continue
		}
		workers := gatherWorkers(n, parents)
		if workers < 1 {
			continue
		}
		ratio := n.ActualRows / n.EstRows
		target := float64(workers + 1)
		if ratio <= 1.4 || math.Abs(ratio-target)/target > 0.25 {
			continue
		}
		set[n] = true
		items = append(items, Item{
			ID:    "parallel-pseudo-dev",
			Level: LevelTip,
			Title: fmt.Sprintf("%s 上的“低估 %.1f×”是假的", n.Title, ratio),
			Why:   fmt.Sprintf("这条查询开了 %d 个并行 worker，每个进程各自完整地扫了一遍、各自建了一份哈希表。计划里显示的实际行数是所有进程之和，所以正好是估算值的 %d 倍——不是统计信息错了。", workers, workers+1),
			Evidence: []string{
				fmt.Sprintf("估算 %s行，实际 %s行，比值 %.2f ≈ %d（worker 数 + 1）",
					fmtNum(n.EstRows), fmtNum(n.ActualRows), ratio, workers+1),
				fmt.Sprintf("该节点挂在 Gather 下，并行度 = %d", workers),
			},
			Fix:    "别为这个数字去 ANALYZE。判断真假偏差的硬标准：节点实际行数超过表本身的总行数，就一定是并行汇总，不是估算错。",
			NodeID: n.ID,
			Table:  baseName(tableOf(n)),
		})
	}
	return items, set
}

// gatherWorkers 沿父链找最近的 Gather，返回它为这条分支开的 worker 数。
func gatherWorkers(n *plan.Node, parents map[*plan.Node]*plan.Node) int {
	for p := parents[n]; p != nil; p = parents[p] {
		if strings.Contains(p.Title, "Gather") {
			if w := numOf(detail(p, "并行度")); w > 0 {
				return int(w)
			}
			return 0
		}
	}
	return 0
}

// ---------- R4：排序落盘 ----------

func ruleDiskSort(nodes []*plan.Node) []Item {
	var items []Item
	for _, n := range nodes {
		if !strings.Contains(n.Title, "Sort") {
			continue
		}
		method := detail(n, "排序方式")
		if !strings.Contains(strings.ToLower(method), "external") {
			continue
		}
		items = append(items, Item{
			ID:    "disk-sort",
			Level: LevelWarn,
			Title: "排序装不下内存，落到临时文件了",
			Why:   "排序所需的内存量由 work_mem 决定（默认通常只有 4MB）。数据超过这个量就要先落盘再归并，磁盘 IO 会比内存排序慢一个数量级。",
			Evidence: []string{
				"排序方式：" + method,
				"排序键：" + strOr(detail(n, "排序键"), "(未知)"),
			},
			Fix:    "两条路：一是减少参与排序的行数和列宽（更早过滤、少 SELECT 几列），二是给这条会话临时调大 work_mem。后者治标，但注意它是每个排序操作各自可用的上限，并发高时会成倍占用内存。",
			SQL:    "SET work_mem = '64MB';  -- 只影响当前会话\n-- 排序数据量稳定超限时，再考虑在 postgresql.conf 里调整",
			NodeID: n.ID,
		})
	}
	return items
}

// ---------- R5：真实的行数估算偏差 ----------

func ruleMisestimate(nodes []*plan.Node, pseudo map[*plan.Node]bool, topLimit bool) []Item {
	var items []Item
	seenTable := map[string]bool{}

	for _, n := range nodes {
		if pseudo[n] || !n.HasActual || n.EstRows <= 0 || n.ActualRows <= 0 {
			continue
		}
		ratio := n.ActualRows / n.EstRows
		if ratio < 10 && ratio > 0.1 {
			continue
		}
		// 顶层是 Limit 的查询，节点实际行数是被"够数就停"截断过的：
		// 估算 31 万、实际取 20 行，这不叫统计信息不准，而是 LIMIT 的语义。
		// 高估方向上就此闭嘴，真有问题由 read-amplification 那条规则来讲。
		if topLimit && ratio < 0.1 {
			continue
		}
		// 只看数据来源节点，聚合/排序的偏差是上游传下来的，单独报会重复
		if !strings.Contains(n.Title, "Scan") && !strings.Contains(n.Title, "Bitmap") {
			continue
		}
		// Bitmap Index Scan 只是位图来源，没有 Relation Name，
		// 它和它的父节点说的是同一件事，报一次就够
		if strings.Contains(n.Title, "Bitmap Index") {
			continue
		}
		table := baseName(tableOf(n))
		if table != "" && seenTable[table] {
			continue
		}
		if table != "" {
			seenTable[table] = true
		}

		var title, why, fix string
		if ratio >= 10 {
			title = fmt.Sprintf("%s 的行数被低估了 %.0f 倍", strOr(table, n.Title), ratio)
			why = "优化器是按统计信息猜行数的，猜少了就会选错连接方式、分配过少的内存。上游所有关于“要处理多少行”的决定都建立在这个错误基数上。"
			fix = "先刷新统计信息（ANALYZE），多数情况直接解决。如果是数据倾斜、或者多列条件之间有相关性，单列统计永远猜不准，可以针对该表调高统计目标，或改用扩展统计。"
		} else {
			title = fmt.Sprintf("%s 的行数被高估了 %.0f 倍", strOr(table, n.Title), 1/ratio)
			why = "优化器以为要处理很多行，实际很少。它会因此选择更重的执行方式（比如预先分区、建大哈希表），这些准备工作最后都白做了。"
			fix = "同样先 ANALYZE。高估常见于多列 GROUP BY 的基数估算——数据库假设各列独立，实际高度相关，于是把分组数乘得离谱。"
		}

		items = append(items, Item{
			ID:    "misestimate",
			Level: LevelWarn,
			Title: title,
			Why:   why,
			Evidence: []string{
				fmt.Sprintf("估算 %s行，实际 %s行", fmtNum(n.EstRows), fmtNum(n.ActualRows)),
				"节点：" + n.Title + " " + n.Sub,
			},
			Fix:    fix,
			SQL:    sqlAnalyze(table),
			NodeID: n.ID,
			Table:  table,
		})
	}
	return items
}

func sqlAnalyze(table string) string {
	if table == "" {
		return "ANALYZE <表名>;"
	}
	return "ANALYZE " + table + ";"
}

// ---------- R6b：只有整条语句的实测行数 ----------
//
// MySQL 5.7 及更早的版本没有 EXPLAIN ANALYZE，PlanLens 只能真实执行一次、
// 用 COUNT 拿到"整条语句返回了多少行"。这时唯一的偏差证据挂在根节点上；
// 不单独报出来，就会出现"树上写着高估 1471×、下面诊断却说一切正常"的自相矛盾。
func ruleTotalOnlyDeviation(res *plan.Result, nodes []*plan.Node) []Item {
	if res == nil || res.Root == nil || !res.Analyzed {
		return nil
	}
	root := res.Root
	if root.EstRows <= 0 || root.ActualRows <= 0 {
		return nil
	}
	// 只要有一个子节点带实测数据，就说明这个库能逐节点测，交给 ruleMisestimate 去说
	for _, n := range nodes {
		if n != root && n.HasActual {
			return nil
		}
	}

	ratio := root.ActualRows / root.EstRows
	if ratio > 0.1 && ratio < 10 {
		return nil
	}

	var title, why string
	if ratio <= 0.1 {
		title = fmt.Sprintf("整条语句的产出被高估了 %.0f 倍", 1/ratio)
		why = "优化器以为这条查询要吐出很多行，实际只有很少。高估会让它预先准备更大的一次性结构（哈希表、排序缓冲、物化表），准备成本最终都白付。"
	} else {
		title = fmt.Sprintf("整条语句的产出被低估了 %.0f 倍", ratio)
		why = "优化器以为这条查询只吐出很少行，实际多得多。低估会让它选更轻的执行方式，行数一涨就开始排队等内存、等临时表。"
	}

	return []Item{{
		ID:    "total_only_dev",
		Level: LevelWarn,
		Title: title,
		Why:   why,
		Evidence: []string{
			fmt.Sprintf("整条语句估算 %s 行，实测返回 %s 行（偏差 %s）", fmtNum(root.EstRows), fmtNum(root.ActualRows), plan.RatioLabel(ratio)),
			"当前数据库版本只能给整条语句的实测行数，逐节点偏差看不到",
		},
		Fix: "先刷新统计信息（MySQL: ANALYZE TABLE），再看过滤条件的选择性是否估偏。" +
			"想看到具体是哪个节点偏了，需要 MySQL 8.0.18 及以上才有 EXPLAIN ANALYZE。",
		SQL:    "ANALYZE TABLE <表名>;",
		NodeID: root.ID,
	}}
}

// ---------- R6：嵌套循环放大 ----------

func ruleNestedLoop(res *plan.Result, nodes []*plan.Node) []Item {
	var items []Item
	work := totalSelfMs(nodes)

	for _, n := range nodes {
		if !strings.Contains(n.Title, "Nested Loop") {
			continue
		}
		loops := 0.0
		for _, c := range n.Children {
			if c.Loops > loops {
				loops = c.Loops
			}
		}
		if loops < 200 {
			continue
		}
		share := 0.0
		if work > 0 {
			// 嵌套循环自身的独占耗时就该接近 0（时间都在子节点里），
			// 拿它算占比没有意义，必须用整棵子树的耗时。
			share = subtreeMs(n) / work
		}
		items = append(items, Item{
			ID:    "nested-loop",
			Level: LevelWarn,
			Title: fmt.Sprintf("嵌套循环把内层查了 %s 次", fmtNum(loops)),
			Why:   "嵌套循环是“外层每来一行，就去内层查一次”。外层行数一多，内层就被反复调用，总成本是乘法关系，很容易放大几十上百倍。",
			Evidence: []string{
				fmt.Sprintf("内层节点循环 %s次", fmtNum(loops)),
				fmt.Sprintf("这棵子树占各节点耗时合计的 %s", pct(share)),
			},
			Fix:    "优先看内层的连接列有没有索引（没有的话每次都要扫全表）。如果内层数据量本来就大，应该让它走 Hash Join / Merge Join——通常把统计信息修准、或者给连接列建索引，优化器自己就会换。",
			NodeID: n.ID,
		})
	}
	return items
}

// ---------- R7：小结果集上的成本占比是噪声 ----------

func ruleSmallResult(res *plan.Result, nodes []*plan.Node) []Item {
	if !res.Analyzed || res.Root == nil {
		return nil
	}
	rows := res.Root.ActualRows
	if rows <= 0 || rows > 500 {
		return nil
	}
	total := res.ExecMs
	if total <= 0 {
		total = float64(res.ElapsedMs)
	}

	var noisy []*plan.Node
	for _, n := range nodes {
		if n.CostShare < 0.08 {
			continue
		}
		// 真花了时间的节点不能算噪声，否则建议自相矛盾
		if total > 0 && n.ActualMs/total > 0.05 {
			continue
		}
		t := n.Title
		if strings.Contains(t, "Sort") || strings.Contains(t, "WindowAgg") || strings.Contains(t, "Aggregate") {
			noisy = append(noisy, n)
		}
	}
	if len(noisy) == 0 {
		return nil
	}
	sort.Slice(noisy, func(i, j int) bool { return noisy[i].CostShare > noisy[j].CostShare })
	if len(noisy) > 2 {
		noisy = noisy[:2]
	}

	var ev []string
	for _, n := range noisy {
		ev = append(ev, fmt.Sprintf("%s 占成本 %.1f%%，实测自身耗时 %s ms",
			n.Title, n.CostShare*100, fmt.Sprintf("%.2f", n.ActualMs)))
	}
	ev = append(ev, fmt.Sprintf("这条查询最终只返回 %s行", fmtNum(rows)))

	return []Item{{
		ID:       "small-result-noise",
		Level:    LevelTip,
		Title:    "排序和聚合的百分比不用管，结果集太小了",
		Why:      "图上的成本占比是按估算成本算的，不是真实耗时占比。当最终结果只有几百行时，对这些行排序、开窗、聚合的代价接近 0，百分比再高也不值得优化。",
		Evidence: ev,
		Fix:      "把注意力放在扫描和连接上。判断一个节点值不值得优化，看它的实测自身耗时，别看成本百分比。",
		NodeID:   noisy[0].ID,
	}}
}
