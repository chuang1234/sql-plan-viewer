package plan

// MySQL 的 EXPLAIN ANALYZE 与 PG 不同：它不返回 JSON，而是一段带缩进的 TREE 文本，
// 形如：
//
//	-> Nested loop inner join  (cost=1.40 rows=1) (actual time=0.05..0.08 rows=1 loops=1)
//	    -> Filter: (o.status = 'paid')  (cost=0.35 rows=1) (actual time=0.03..0.04 rows=1 loops=1)
//	        -> Table scan on o  (cost=0.35 rows=1) (actual time=0.03..0.04 rows=1 loops=1)
//
// 所以这里要把文本按缩进还原成树，再抽括号里的 cost / actual 数值。
// 每一层缩进默认 4 个空格，但也见过 2 个空格，因此按"最小正缩进"自适应。

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	// (cost=1.40 rows=1) 或 (cost=1.40..2.00 rows=1)
	reCost = regexp.MustCompile(`\(cost=([0-9.]+)(?:\.\.([0-9.]+))?\s+rows=([0-9.]+)\)`)
	// (actual time=0.05..0.08 rows=1 loops=1)
	reActual = regexp.MustCompile(`\(actual time=([0-9.]+)\.\.([0-9.]+)\s+rows=([0-9.]+)\s+loops=([0-9]+)\)`)
	// 行首的箭头
	reArrow = regexp.MustCompile(`^(\s*)->\s?(.*)$`)
)

type rawAnalyzeLine struct {
	depth   int
	title   string
	cost    float64
	estRows float64
	actMs   float64 // 该节点累计实际耗时（end - start 的 end）
	actRows float64
	loops   float64
}

// FromMySQLAnalyze 解析 EXPLAIN ANALYZE 的 TREE 文本。
func FromMySQLAnalyze(raw string) (*Result, error) {
	lines := parseAnalyzeLines(raw)
	if len(lines) == 0 {
		return nil, fmt.Errorf("无法解析 EXPLAIN ANALYZE 输出：没有找到 '->' 节点行")
	}

	// 先建节点，再用缩进栈拼父子关系
	nodes := make([]*Node, len(lines))
	for i, l := range lines {
		n := &Node{
			Kind:       mysqlAnalyzeKind(l.title),
			Title:      mysqlAnalyzeTitle(l.title),
			Sub:        mysqlAnalyzeSub(l.title),
			EstRows:    l.estRows,
			HasActual:  true,
			ActualRows: l.actRows,
			// MySQL 报的是该节点的累计实际耗时（end 时间），
			// 必须带上，否则 computeSelf 全是 0，整个实测就没有时间维度了。
			ActualMs: l.actMs,
			Loops:    l.loops,
			Rows:     fmt.Sprintf("%s → %s", formatRows(l.estRows), formatRows(l.actRows)),
			// 这里先放"累计成本"（MySQL 的 cost= 含子节点），
			// 拼完树后再用 subtractChildrenCost 换成自身独占成本。
			Cost: l.cost,
		}
		d := make([]KV, 0, 10)
		d = appendDetail(d, "预估行数", formatRows(l.estRows))
		d = appendDetail(d, "实际行数", formatRows(l.actRows))
		d = appendDetail(d, "累计实际耗时", fmt.Sprintf("%.3f ms", l.actMs))
		d = appendDetail(d, "循环次数", formatRows(l.loops))
		if ratio := rowRatioOf(l.estRows, l.actRows); ratio >= 10 || (ratio > 0 && ratio <= 0.1) {
			n.Flags = append(n.Flags, "估算偏差 "+ratioLabel(ratio))
		}
		if l.actRows == 0 {
			n.Flags = append(n.Flags, "返回 0 行")
		}
		if l.loops > 1 && l.actRows > 0 {
			d = appendDetail(d, "每次循环行数", formatRows(l.actRows/l.loops))
		}
		n.Details = d
		nodes[i] = n
	}

	root := &Node{Kind: "query", Title: "查询计划", HasActual: true}
	stack := []int{-1} // 栈里存的是"当前深度对应的节点下标"
	for i, l := range lines {
		for len(stack) > 1 && lines[stack[len(stack)-1]].depth >= l.depth {
			stack = stack[:len(stack)-1]
		}
		parentIdx := stack[len(stack)-1]
		if parentIdx < 0 {
			root.Children = append(root.Children, nodes[i])
		} else {
			nodes[parentIdx].Children = append(nodes[parentIdx].Children, nodes[i])
		}
		stack = append(stack, i)
	}

	// 先记下"根节点累计耗时"，这是整条查询的真实耗时。
	// 必须在 computeSelf 之前取：那之后 ActualMs 会被改写成"自身耗时"，
	// 拿它当总耗时就会得到 0.00 ms。
	var totalMs, totalRows float64
	for _, c := range root.Children {
		totalMs += c.ActualMs
		totalRows += c.ActualRows
	}

	// 自身耗时 = 本节点累计耗时 − 子节点累计耗时之和
	var computeSelf func(n *Node) float64
	computeSelf = func(n *Node) float64 {
		var childSum float64
		for _, c := range n.Children {
			childSum += computeSelf(c)
		}
		self := n.ActualMs - childSum
		if self < 0 {
			self = 0
		}
		n.ActualMs = self
		return self + childSum
	}
	for _, c := range root.Children {
		computeSelf(c)
	}

	// 成本同理：MySQL 的 cost= 是该节点的累计成本（含子节点），
	// 前端要的是"自身独占成本"才能画占比条，所以先记下累计值再相减。
	cumCost := make(map[*Node]float64, len(nodes))
	for _, n := range nodes {
		cumCost[n] = n.Cost
	}
	var computeSelfCost func(n *Node) float64
	computeSelfCost = func(n *Node) float64 {
		var childSum float64
		for _, c := range n.Children {
			childSum += computeSelfCost(c)
		}
		self := cumCost[n] - childSum
		if self < 0 {
			self = 0
		}
		n.Cost = self
		return self + childSum
	}
	var totalCost float64
	for _, c := range root.Children {
		totalCost += computeSelfCost(c)
	}
	root.Cost = 0

	// 根节点自己不在执行计划里，自身耗时记 0；
	// 总耗时与总行数来自上面取到的累计值。
	root.ActualMs = 0
	root.ActualRows = totalRows
	root.Rows = formatRows(totalRows)

	res := &Result{
		Driver:    "mysql",
		Root:      root,
		Analyzed:  true,
		ExecMs:    totalMs,
		TotalCost: totalCost,
		Notes:     []string{"MySQL 的 EXPLAIN ANALYZE 以 TREE 文本返回，语句被真实执行；成本列为该版本输出的估算值。"},
	}
	res.Finalize()
	return res, nil
}

// parseAnalyzeLines 把文本行解析成带深度和数值的结构。
func parseAnalyzeLines(raw string) []rawAnalyzeLine {
	type candidate struct {
		indent int
		text   string
	}
	var cands []candidate
	minIndent := -1

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		m := reArrow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		indent := len(m[1])
		if minIndent < 0 || indent < minIndent {
			minIndent = indent
		}
		cands = append(cands, candidate{indent: indent, text: strings.TrimSpace(m[2])})
	}
	if len(cands) == 0 {
		return nil
	}

	// 推断缩进宽度：取所有正缩进差值的最大公约数近似（常见 2 或 4）
	step := 4
	if minIndent > 0 {
		step = minIndent
	}
	// 如果存在比 step 更细的缩进，缩小到能整除的最小值
	for _, c := range cands {
		d := c.indent - minIndent
		if d > 0 && d < step {
			step = d
		}
	}
	if step <= 0 {
		step = 4
	}

	out := make([]rawAnalyzeLine, 0, len(cands))
	for _, c := range cands {
		depth := (c.indent - minIndent) / step
		if depth < 0 {
			depth = 0
		}

		l := rawAnalyzeLine{depth: depth, loops: 1}

		if m := reCost.FindStringSubmatch(c.text); m != nil {
			l.cost = mustFloat(m[1])
			l.estRows = mustFloat(m[3])
		}
		if m := reActual.FindStringSubmatch(c.text); m != nil {
			l.actMs = mustFloat(m[2])
			l.actRows = mustFloat(m[3])
			l.loops = mustFloat(m[4])
			if l.loops <= 0 {
				l.loops = 1
			}
		}

		// 标题 = 去掉两段括号后的描述
		title := reActual.ReplaceAllString(c.text, "")
		title = reCost.ReplaceAllString(title, "")
		l.title = strings.TrimSpace(title)

		out = append(out, l)
	}
	return out
}

func mustFloat(s string) float64 {
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f
}

// mysqlAnalyzeTitle 从 "Index lookup on o using idx (status='x')" 里取出节点名。
func mysqlAnalyzeTitle(title string) string {
	t := strings.TrimSpace(title)
	// 去掉末尾残留的过滤条件括号
	if i := strings.Index(t, "  ("); i > 0 {
		t = t[:i]
	}
	if len(t) > 46 {
		t = t[:46] + "…"
	}
	return t
}

// mysqlAnalyzeSub 提取表别名与索引名，放在副标题里。
func mysqlAnalyzeSub(title string) string {
	low := strings.ToLower(title)
	if i := strings.Index(low, " on "); i >= 0 {
		return strings.TrimSpace(title[i+4:])
	}
	return ""
}

func mysqlAnalyzeKind(title string) string {
	low := strings.ToLower(title)
	switch {
	case strings.Contains(low, "table scan"), strings.Contains(low, "index scan"),
		strings.Contains(low, "covering index scan"):
		return "scan"
	case strings.Contains(low, "index lookup"), strings.Contains(low, "index range scan"),
		strings.Contains(low, "single-row index lookup"), strings.Contains(low, "index skip scan"),
		strings.Contains(low, "constant row"):
		return "index"
	case strings.Contains(low, "join"):
		return "join"
	case strings.Contains(low, "sort"):
		return "sort"
	case strings.Contains(low, "aggregate"), strings.Contains(low, "group"):
		return "group"
	case strings.Contains(low, "materialize"):
		return "materialize"
	case strings.Contains(low, "union"):
		return "union"
	case strings.Contains(low, "filter"):
		return "other"
	}
	return "other"
}
