package plan

import (
	"errors"
	"fmt"
	"strings"
)

// FromPostgres 把 EXPLAIN (FORMAT JSON) 的输出转成统一模型。
// PostgreSQL 返回的是一个数组，取第一个元素即可。
func FromPostgres(doc []any) (*Result, error) {
	if len(doc) == 0 {
		return nil, errors.New("不是有效的 PostgreSQL EXPLAIN JSON：结果为空")
	}
	top, ok := doc[0].(map[string]any)
	if !ok {
		return nil, errors.New("不是有效的 PostgreSQL EXPLAIN JSON")
	}
	planMap, ok := top["Plan"].(map[string]any)
	if !ok {
		return nil, errors.New("不是有效的 PostgreSQL EXPLAIN JSON：缺少 Plan")
	}

	root, total, _ := pgNode(planMap)

	res := &Result{
		Driver:    "postgres",
		Root:      root,
		TotalCost: total,
	}
	if _, ok := planMap["Actual Total Time"]; ok {
		res.Analyzed = true
	}
	if ex, ok := top["Execution Time"]; ok {
		res.ExecMs = num(ex)
		res.Notes = append(res.Notes, fmt.Sprintf("数据库实测执行耗时 %.2f ms（EXPLAIN ANALYZE，语句被真实执行）", res.ExecMs))
	}
	if pt, ok := top["Planning Time"]; ok {
		res.Notes = append(res.Notes, fmt.Sprintf("规划耗时 %.2f ms", num(pt)))
	}
	res.Finalize()
	return res, nil
}

// pgNode 返回节点本身、它的"总成本"，以及它的含子总耗时（inclusive）。
// 父节点用总成本差值算出自身独占成本；耗时同理，必须用子节点的含子总耗时来扣，
// 否则会把已经扣过一次的独占耗时再扣一次，父节点耗时会被重复计算。
func pgNode(m map[string]any) (*Node, float64, float64) {
	nodeType := text(m["Node Type"])

	n := &Node{Kind: pgKind(nodeType), Title: nodeType}

	rel := text(m["Relation Name"])
	alias := text(m["Alias"])
	sub := rel
	if alias != "" && alias != rel {
		sub = rel + " (" + alias + ")"
	}
	if idx := text(m["Index Name"]); idx != "" {
		if rel == "" {
			sub = idx
		} else {
			sub = strings.TrimSpace(sub + " · " + idx)
		}
	}
	if jt := text(m["Join Type"]); jt != "" {
		if rel == "" {
			sub = jt + " Join"
		} else {
			sub = strings.TrimSpace(sub + " (" + jt + ")")
		}
	}
	n.Sub = sub

	var children []*Node
	var childTotal float64
	var childInclusiveMs float64
	if arr, ok := m["Plans"].([]any); ok {
		for _, e := range arr {
			em, ok := e.(map[string]any)
			if !ok {
				continue
			}
			child, ct, ci := pgNode(em)
			children = append(children, child)
			childTotal += ct
			childInclusiveMs += ci
		}
	}
	n.Children = children

	total := num(m["Total Cost"])
	startup := num(m["Startup Cost"])
	n.Cost = total - childTotal
	if n.Cost < 0 {
		n.Cost = 0
	}

	planRows := num(m["Plan Rows"])
	actualRows, hasActual := m["Actual Rows"]
	actualLoops := num(m["Actual Loops"])
	if actualLoops <= 0 {
		actualLoops = 1
	}

	n.EstRows = planRows
	n.HasActual = hasActual
	if hasActual {
		// PG 的 Actual Rows 和 Plan Rows 都是"每次循环"的量。
		// 界面要的是总量，所以两边一起乘 loops——只乘一边会让 loops>1 的节点
		// 凭空多出一个 loops 倍的"估算偏差"，那是假的。
		n.ActualRows = num(actualRows) * actualLoops
		n.Loops = actualLoops
		n.EstRows = planRows * actualLoops
	}

	// 自身耗时 = (本节点总耗时 × 循环数) − 所有子节点的含子总耗时
	inclusiveMs := num(m["Actual Total Time"]) * actualLoops
	selfMs := inclusiveMs - childInclusiveMs
	if selfMs < 0 {
		selfMs = 0
	}
	if hasActual {
		n.ActualMs = selfMs
	}

	d := make([]KV, 0, 12)
	d = appendDetail(d, "启动成本", text(m["Startup Cost"]))
	d = appendDetail(d, "总成本", text(m["Total Cost"]))
	d = appendDetail(d, "预估行数", text(m["Plan Rows"]))
	d = appendDetail(d, "预估行宽", text(m["Plan Width"]))
	d = appendDetail(d, "索引条件", text(m["Index Cond"]))
	d = appendDetail(d, "过滤条件", text(m["Filter"]))
	d = appendDetail(d, "重检条件", text(m["Recheck Cond"]))
	d = appendDetail(d, "哈希条件", text(m["Hash Cond"]))
	d = appendDetail(d, "合并条件", text(m["Merge Cond"]))
	d = appendDetail(d, "排序键", text(m["Sort Key"]))
	d = appendDetail(d, "排序方式", text(m["Sort Method"]))
	d = appendDetail(d, "并行度", text(m["Workers Planned"]))

	// 有真实执行数据时才展示实测列（EXPLAIN ANALYZE）
	if hasActual {
		d = appendDetail(d, "实际行数", formatRows(n.ActualRows))
		d = appendDetail(d, "实际自身耗时", fmt.Sprintf("%.2f ms", selfMs))
		d = appendDetail(d, "累计实际耗时", fmt.Sprintf("%.2f ms", num(m["Actual Total Time"])*actualLoops))
		d = appendDetail(d, "循环次数", text(actualLoops))
		d = appendDetail(d, "过滤器移除行数", text(m["Rows Removed by Filter"]))
		n.Rows = fmt.Sprintf("%s → %s", formatRows(n.EstRows), formatRows(n.ActualRows))
		if ratio := rowRatioOf(planRows, n.ActualRows); ratio >= 10 || (ratio > 0 && ratio <= 0.1) {
			n.Flags = append(n.Flags, fmt.Sprintf("估算偏差 %s", ratioLabel(ratio)))
		}
	} else {
		n.Rows = formatRows(planRows)
	}

	switch {
	case nodeType == "Seq Scan":
		n.Flags = append(n.Flags, "全表扫描")
	case nodeType == "Index Scan", nodeType == "Index Only Scan", nodeType == "Bitmap Index Scan":
		if nodeType == "Index Only Scan" {
			n.Flags = append(n.Flags, "仅索引扫描")
		}
	case nodeType == "Bitmap Heap Scan":
		n.Flags = append(n.Flags, "位图回表")
	}

	if nodeType == "Sort" {
		if sm := text(m["Sort Method"]); strings.Contains(strings.ToLower(sm), "external") {
			n.Flags = append(n.Flags, "磁盘排序")
		}
	}
	if nodeType == "Hash" {
		if b := num(m["Batches"]); b > 1 {
			n.Flags = append(n.Flags, "哈希溢出到磁盘")
		}
	}
	if hasActual {
		removed := num(m["Rows Removed by Filter"])
		if removed > 0 && removed > n.ActualRows*10 {
			n.Flags = append(n.Flags, "过滤掉绝大部分行")
		}
	}

	sortDetails(d, []string{
		"启动成本", "总成本", "预估行数", "预估行宽",
		"实际行数", "实际耗时", "循环次数",
		"索引条件", "过滤条件", "重检条件", "哈希条件", "合并条件",
		"排序键", "排序方式", "过滤器移除行数", "并行度",
	})
	n.Details = d

	_ = startup
	return n, total, inclusiveMs
}

func pgKind(nodeType string) string {
	switch {
	case strings.Contains(nodeType, "Scan"):
		if nodeType == "Seq Scan" {
			return "scan"
		}
		return "index"
	case strings.Contains(nodeType, "Join"):
		return "join"
	case nodeType == "Hash":
		return "join"
	case nodeType == "Sort", nodeType == "Incremental Sort":
		return "sort"
	case strings.Contains(nodeType, "Aggregate"), nodeType == "Group":
		return "group"
	case nodeType == "Materialize":
		return "materialize"
	case nodeType == "Append", nodeType == "Merge Append", nodeType == "Union":
		return "union"
	case strings.Contains(nodeType, "Gather"):
		return "other"
	}
	return "other"
}
