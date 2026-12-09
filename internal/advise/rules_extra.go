package advise

// Q4 / Q7 / Q8 三条补充规则。
//
// 这三条是上一轮在 OMS 三表实测里暴露出来的漏报：
//	Q4  深分页 OFFSET 10 万，扫了 10 万行只返回 20 行 —— 老规则一条都没报
//	Q7  两张一对多子表 JOIN 到同一个主表键，中间结果按乘积放大 —— 冗余 JOIN 规则不覆盖（列确实被用了）
//	Q8  反连接巡检，返回 0 行却花了一秒多 —— 没有任何"坏节点"可指，需要一条兜底
//
// 共同约束：只报能挂住证据的结论。数字全部取自这条查询自己的计划，
// 拿不到实测数据（没开"实测行数"或数据库只给总行数）就不报。

import (
	"fmt"
	"regexp"
	"strings"

	"sql-plan-viewer/internal/plan"
)

// ---------- Q4：读了很多行，只返回很少 ----------

var (
	reLimitClause = regexp.MustCompile(`(?i)\blimit\b|\boffset\b|\bfetch\s+first\b`)
	reAggCall     = regexp.MustCompile(`(?i)\b(?:count|sum|avg|min|max|array_agg|string_agg)\s*\(`)
)

// ruleReadAmplification：扫描节点读了上万行，最终结果却只有个位数/几十行。
//
// 只在"带 LIMIT/OFFSET 且顶层没有聚合"的查询上判断：
// 聚合（count/sum）本来就要读全表，把"读 150 万行返回 1 行"报成浪费是错的。
func ruleReadAmplification(res *plan.Result, sqlText string, nodes []*plan.Node) []Item {
	if res == nil || res.Root == nil || !res.Analyzed {
		return nil
	}
	if !reLimitClause.MatchString(sqlText) || reAggCall.MatchString(sqlText) {
		return nil
	}

	final := finalOutputRows(res)
	if final <= 0 {
		return nil
	}

	var worst *plan.Node
	read := 0.0
	for _, n := range nodes {
		if n == res.Root || !n.HasActual {
			continue
		}
		if n.Kind != "scan" && n.Kind != "index" {
			continue
		}
		rows := n.ActualRows
		if rows > read {
			read = rows
			worst = n
		}
	}
	if worst == nil || read < 10000 {
		return nil
	}
	if read/final < 100 {
		return nil
	}

	return []Item{{
		ID:    "read-amplification",
		Level: LevelWarn,
		Title: fmt.Sprintf("为了 %s 行结果，读了 %s 行", fmtNum(final), fmtNum(read)),
		Why: "分页条件让数据库先把前面的行全部“数过去”，而且每行都要回表判断过滤条件。" +
			"翻得越深越慢，这和有没有索引没关系——是 OFFSET 的语义决定的。",
		Evidence: []string{
			fmt.Sprintf("扫描节点 %s 实际读了 %s 行", worst.Title, fmtNum(read)),
			fmt.Sprintf("整条查询最终只返回 %s 行（放大 %.0f 倍）", fmtNum(final), read/final),
		},
		Fix: "把 OFFSET 换成 keyset 分页：用上一页最后一行的排序值做上界，" +
			"让数据库从索引的确定位置开始扫。或者先用子查询只取主键，再回表取宽列。",
		SQL: fmt.Sprintf(
			"-- keyset：上一页最后一行的排序值\n"+
				"WHERE ... AND %s < :上一页最后一行\n"+
				"ORDER BY %s DESC\n"+
				"LIMIT 20;",
			orderKeyOf(worst), orderKeyOf(worst)),
		NodeID: worst.ID,
	}}
}

// finalOutputRows 取"这条查询最终吐出多少行"。
// 顶层通常是 Limit / Aggregate；根节点是合成的包装，自己没有实际行数。
func finalOutputRows(res *plan.Result) float64 {
	if res.Root == nil {
		return 0
	}
	// PG 的根节点就是计划里最顶上那个真实节点（Limit / Aggregate）；
	// MySQL 的根是合成的"查询计划"包装，真正的一层在 Children[0]。
	if res.Root.Kind == "query" && len(res.Root.Children) > 0 {
		top := res.Root.Children[0]
		if top.HasActual {
			return top.ActualRows
		}
		return top.EstRows
	}
	if res.Root.HasActual {
		return res.Root.ActualRows
	}
	return res.Root.EstRows
}

// orderKeyOf 从扫描节点的过滤/索引信息里猜排序键；猜不到就给占位符。
func orderKeyOf(n *plan.Node) string {
	if n == nil {
		return "<排序列>"
	}
	if key := strings.TrimSpace(detail(n, "索引列")); key != "" {
		return key
	}
	if idx := strings.TrimSpace(detail(n, "实际索引")); idx != "" {
		return fmt.Sprintf("<%s 对应的列>", idx)
	}
	return "<排序列>"
}

// ---------- Q7：两张一对多子表连到同一个键 ----------

var reJoinOn = regexp.MustCompile(
	"(?i)\\bjoin\\s+([a-z_][\\w$]*)\\s*(?:as\\s+)?([a-z_][\\w$]*)?\\s+on\\s+" +
		"([a-z_][\\w$]*)\\s*\\.\\s*([a-z_][\\w$]*)\\s*=\\s*([a-z_][\\w$]*)\\s*\\.\\s*([a-z_][\\w$]*)")

type joinKey struct {
	parentAlias string
	parentCol   string
	childAlias  string
	childTable  string
}

// parseJoinKeys 抠出 "JOIN 子表 ON x.col = y.col" 里的连接键，并判断哪一侧是父表。
// 判断办法：别名等于这处 JOIN 自己的别名的那一侧是子表，另一侧是父表。
func parseJoinKeys(sqlText string) []joinKey {
	var out []joinKey
	for _, m := range reJoinOn.FindAllStringSubmatch(sqlText, -1) {
		table := cleanIdent(m[1])
		alias := strings.ToLower(m[2])
		leftA, leftC := strings.ToLower(m[3]), strings.ToLower(m[4])
		rightA, rightC := strings.ToLower(m[5]), strings.ToLower(m[6])

		// ON 里可能写成 "JOIN c ON c.a_id = o.id"，也可能是反过来的 "o.id = c.a_id"
		if alias != "" && leftA == alias {
			out = append(out, joinKey{parentAlias: rightA, parentCol: rightC, childAlias: leftA, childTable: table})
			continue
		}
		if alias != "" && rightA == alias {
			out = append(out, joinKey{parentAlias: leftA, parentCol: leftC, childAlias: rightA, childTable: table})
			continue
		}
		// 没写别名：按"子表名出现在 ON 左侧就认为它是子表"的保守假设
		if table != "" && strings.HasSuffix(strings.ToLower(table), leftA) {
			out = append(out, joinKey{parentAlias: rightA, parentCol: rightC, childAlias: leftA, childTable: table})
			continue
		}
		out = append(out, joinKey{parentAlias: leftA, parentCol: leftC, childAlias: rightA, childTable: table})
	}
	return out
}

// ruleJoinProduct：两张以上子表 JOIN 到同一个主表键时，中间结果是各子表行数的乘积。
// 结构上不是"冗余 JOIN"（子表的列确实被用了），所以老规则报不出来。
func ruleJoinProduct(sqlText string, res *plan.Result, nodes []*plan.Node) []Item {
	keys := parseJoinKeys(sqlText)
	if len(keys) < 2 {
		return nil
	}

	groups := map[string][]joinKey{}
	var order []string
	for _, k := range keys {
		g := k.parentAlias + "." + k.parentCol
		if _, ok := groups[g]; !ok {
			order = append(order, g)
		}
		groups[g] = append(groups[g], k)
	}

	var items []Item
	for _, g := range order {
		ks := groups[g]
		tables := map[string]bool{}
		for _, k := range ks {
			tables[baseName(k.childTable)] = true
		}
		if len(tables) < 2 {
			continue
		}

		var names []string
		for t := range tables {
			names = append(names, t)
		}
		sortStrings(names)

		item := Item{
			ID:    "join-product",
			Level: LevelWarn,
			Title: fmt.Sprintf("%s 与 %s 同时连到 %s，中间结果按乘积放大", names[0], names[1], g),
			Why: "两张一对多子表 JOIN 到同一张主表时，一条主表记录会被展开成 A 行 × B 行。" +
				"count(DISTINCT 主键) 能救计数，但 sum / avg 拿到的是被重复叠加的行，数字会直接放大。",
			Evidence: []string{
				fmt.Sprintf("%s 都挂在同一个连接键 %s", strings.Join(names, " 与 "), g),
			},
			Fix: "金额/数量本来在主表上，就别 JOIN 子表；确实要两个指标，先把各自子表按主表键聚成一行，再连主表。" +
				"这类写法同时把中间结果从乘积降回 1:1，慢和算错一起解决。",
			SQL: joinProductSample(names, g),
		}

		if res != nil && res.Analyzed {
			if n, mult := joinMultiplier(res, nodes, ks); n != nil && mult > 1.2 {
				item.Evidence = append(item.Evidence,
					fmt.Sprintf("计划里 %s 产出 %s 行，而外层只有 %s 行（×%.1f）",
						n.Title, fmtNum(n.ActualRows), fmtNum(outerRows(n)), mult))
				item.NodeID = n.ID
			}
		} else {
			// 没开实测时只能用估算行数说话，同样能看出乘积
			if n, mult := joinMultiplier(res, nodes, ks); n != nil && mult > 1.2 {
				item.Evidence = append(item.Evidence,
					fmt.Sprintf("估算：连接节点 %s 产出 %s 行，外层 %s 行（×%.1f）",
						n.Title, fmtNum(n.EstRows), fmtNum(outerRows(n)), mult))
				item.NodeID = n.ID
			}
		}

		items = append(items, item)
	}
	return items
}

// joinMultiplier 找到把这两张子表都吞进去的那个连接节点，返回它和外层的行数倍数。
func joinMultiplier(res *plan.Result, nodes []*plan.Node, ks []joinKey) (*plan.Node, float64) {
	var best *plan.Node
	depthBest := -1
	for _, n := range nodes {
		if n == res.Root {
			continue
		}
		// 连接节点在不同库里的 kind 不一样：PG 的 Hash Join 是 join，
		// Nested Loop 落到了 other；MySQL 的 JOIN 节点又是 join。按标题兜一遍。
		if n.Kind != "join" &&
			!strings.Contains(n.Title, "Join") &&
			!strings.Contains(n.Title, "Nested Loop") {
			continue
		}
		hit := map[string]bool{}
		for _, t := range tablesUnder(n) {
			hit[t] = true
		}
		ok := true
		for _, k := range ks {
			// MySQL 的计划里子节点只写别名（"l using IDX_OI_ORDER_ID"），
			// PG 写的是表名（"om_order_line (l)"），两种都要认。
			if !hit[baseName(strings.ToLower(k.childTable))] && !hit[strings.ToLower(k.childAlias)] {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if depthBest < 0 || n.Depth < depthBest {
			best = n
			depthBest = n.Depth
		}
	}
	if best == nil || len(best.Children) == 0 {
		return nil, 0
	}

	rows := best.ActualRows
	if rows <= 0 {
		rows = best.EstRows
	}
	outer := outerChild(best)
	outerN := outerRows(best)
	if rows <= 0 || outerN <= 0 {
		return nil, 0
	}
	_ = outer
	return best, rows / outerN
}

// outerChild：嵌套循环的第一个子节点是"外层"，其余是被反复放大的内层。
func outerChild(n *plan.Node) *plan.Node {
	if n == nil || len(n.Children) == 0 {
		return nil
	}
	return n.Children[0]
}

func outerRows(n *plan.Node) float64 {
	c := outerChild(n)
	if c == nil {
		return 0
	}
	if c.ActualRows > 0 {
		return c.ActualRows
	}
	return c.EstRows
}

// tablesUnder 收集一棵子树里出现过的表名（来自 scan 节点的 Sub）。
func tablesUnder(n *plan.Node) []string {
	var out []string
	var walk func(*plan.Node)
	walk = func(x *plan.Node) {
		if t := tableOf(x); t != "" && (x.Kind == "scan" || x.Kind == "index") {
			out = append(out, baseName(strings.ToLower(t)))
		}
		for _, c := range x.Children {
			walk(c)
		}
	}
	walk(n)
	return out
}

func joinProductSample(names []string, key string) string {
	parts := strings.SplitN(key, ".", 2)
	parentCol := parts[len(parts)-1]
	var b strings.Builder
	b.WriteString("-- 每个子表先聚成“一单一行”，再连主表，中间结果回到 1:1\n")
	b.WriteString("SELECT o.统计列, l.子表指标, p.子表指标\n")
	b.WriteString("FROM 主表 o\n")
	for i, t := range names {
		alias := fmt.Sprintf("x%d", i+1)
		b.WriteString(fmt.Sprintf(
			"JOIN (SELECT %s, 聚合列 FROM %s GROUP BY %s) %s ON %s.%s = o.%s\n",
			parentCol, t, parentCol, alias, alias, parentCol, parentCol))
	}
	b.WriteString("GROUP BY o.统计列;")
	return b.String()
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// ---------- Q8：最耗时节点兜底 ----------

// ruleSlowestNode：给"哪里都看不出错、但就是慢"的查询一个落点。
// 反连接/去重/巡检这类 SQL 没有坏节点，只是天生贵——不指出来，用户会觉得工具没话说。
func ruleSlowestNode(res *plan.Result, nodes []*plan.Node, others []Item) []Item {
	if res == nil || res.Root == nil || !res.Analyzed {
		return nil
	}
	work := totalSelfMs(nodes)
	if work < 300 {
		return nil
	}

	var slowest *plan.Node
	best := 0.0
	for _, n := range nodes {
		if n == res.Root || !n.HasActual {
			continue
		}
		if n.ActualMs > best {
			best = n.ActualMs
			slowest = n
		}
	}
	if slowest == nil || best <= 0 {
		return nil
	}
	share := best / work
	if share < 0.3 {
		return nil
	}
	real := 0
	for _, it := range others {
		if it.Level != LevelTip {
			real++
		}
		if it.NodeID == slowest.ID {
			return nil // 已经有结论指向这个节点了，别重复
		}
	}
	if real >= 2 {
		return nil // 已经有两条实打实的问题要处理，这条“时间花在哪”的提示只会添乱
	}

	// 反连接/巡检语义：为了证明"不存在"，必须把两边都读干净，结果 0 行也照样贵。
	// 这种查询标题里必须直接出现"0 行"，否则用户只会看到"时间花在某个普通扫描上"。
	if anti := findAntiJoin(res.Root); anti != nil && anti.HasActual && anti.ActualRows <= 0 &&
		anti.ActualMs >= work*0.2 {
		for _, it := range others {
			if it.NodeID == anti.ID {
				return nil
			}
		}
		ev := []string{
			fmt.Sprintf("反连接节点 %s 自身耗时 %.0f ms，占各节点合计的 %s", anti.Title, anti.ActualMs, pct(anti.ActualMs/work)),
			fmt.Sprintf("它估算会命中 %s 行，实际一条都没有", fmtNum(anti.EstRows)),
		}
		if reads := biggestReads(anti, 2); len(reads) >= 2 && reads[1].ActualRows >= reads[0].ActualRows*0.1 {
			var parts []string
			for _, r := range reads {
				parts = append(parts, fmt.Sprintf("%s %s 行", r.Title, fmtNum(r.ActualRows)))
			}
			ev = append(ev, "两张表都得读干净："+strings.Join(parts, "、"))
		} else if slowest != anti {
			ev = append(ev, fmt.Sprintf("最费时的一步是 %s（%.0f ms）", slowest.Title, best))
		}
		return []Item{{
			ID:    "slowest-node",
			Level: LevelTip,
			Title: fmt.Sprintf("反连接花了 %.0f ms，只为确认“一行都没有”", anti.ActualMs),
			Why: "反连接要证明“一条都不存在”，必须把两张表都读干净才能下结论。" +
				"这类核对 SQL 的成本和结果行数无关，返回 0 行也一样贵。",
			Evidence: ev,
			Fix: "这类“有没有脏数据”的巡检 SQL 天生贵：放低峰跑、或者改成抽样/增量（只查最近 N 天）。" +
				"如果只是要个大概，可以先用 limit 抽样评估，再决定要不要全量核对。",
			NodeID: anti.ID,
		}}
	}

	var ev []string
	ev = append(ev, fmt.Sprintf("%s 自身耗时 %.0f ms，占各节点合计的 %s", slowest.Title, best, pct(share)))
	if slowest.ActualRows <= 0 && slowest.EstRows > 0 {
		ev = append(ev, fmt.Sprintf("它估算出来 %s 行，实际一行都没有", fmtNum(slowest.EstRows)))
	} else if slowest.ActualRows > 0 {
		ev = append(ev, fmt.Sprintf("它实际处理了 %s 行", fmtNum(slowest.ActualRows)))
	}

	title := fmt.Sprintf("时间主要花在 %s（%.0f ms，%s）", slowest.Title, best, pct(share))
	why := "没有哪个节点“做错了”，就是这条语句本身要做的工作量大。"
	fix := "先确认这类 SQL 是不是必须实时跑：核对/巡检类可以放低峰、或改成增量（只查最近变更的数据）。" +
		"如果确实要实时，缩窄过滤范围、或把子表的全表扫描换成按主键/索引的批量探测。"

	return []Item{{
		ID:       "slowest-node",
		Level:    LevelTip,
		Title:    title,
		Why:      why,
		Evidence: ev,
		Fix:      fix,
		NodeID:   slowest.ID,
	}}
}

// biggestReads 找出子树里读行数最多的几个扫描节点，用来讲"两边各读了多干净"。
func biggestReads(root *plan.Node, n int) []*plan.Node {
	var out []*plan.Node
	var walk func(*plan.Node)
	walk = func(x *plan.Node) {
		if (x.Kind == "scan" || x.Kind == "index") && x.ActualRows > 0 {
			out = append(out, x)
			for i := len(out) - 1; i > 0 && out[i].ActualRows > out[i-1].ActualRows; i-- {
				out[i], out[i-1] = out[i-1], out[i]
			}
		}
		for _, c := range x.Children {
			walk(c)
		}
	}
	walk(root)
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// nodeText 把节点的类型信息拼成一串，方便做关键字判断。
// "Anti Join" 这类语义既可能落在 Title，也可能落在 Sub 或 Details 里。
func nodeText(n *plan.Node) string {
	var b strings.Builder
	b.WriteString(n.Title)
	b.WriteString(" ")
	b.WriteString(n.Sub)
	for _, d := range n.Details {
		b.WriteString(" ")
		b.WriteString(d.K)
		b.WriteString(" ")
		b.WriteString(d.V)
	}
	return b.String()
}

func findAntiJoin(root *plan.Node) *plan.Node {
	var hit *plan.Node
	var walk func(*plan.Node)
	walk = func(n *plan.Node) {
		if hit != nil {
			return
		}
		if n.Kind == "join" && strings.Contains(strings.ToLower(nodeText(n)), "anti") {
			hit = n
			return
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	return hit
}

// totalSelfMs 把所有节点的"自身耗时"加起来。
// 并行查询里各节点的累计耗时包含 worker 时间，会比墙钟大，
// 所以占比要用这个合计做分母，否则会出现"占整条查询 221%"这种读数。
func totalSelfMs(nodes []*plan.Node) float64 {
	var s float64
	for _, n := range nodes {
		if n.HasActual {
			s += n.ActualMs
		}
	}
	return s
}
