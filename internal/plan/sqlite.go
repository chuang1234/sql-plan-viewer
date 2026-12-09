package plan

import (
	"strings"
)

// SQLiteRow 对应 EXPLAIN QUERY PLAN 的一行：id / parent / notused / detail。
type SQLiteRow struct {
	ID     int64
	Parent int64
	Detail string
}

// FromSQLite 把 EXPLAIN QUERY PLAN 的扁平行还原成树。
// SQLite 不提供成本估算，只能表达访问路径与嵌套关系，
// 因此这里不计算成本占比，界面会退化为"结构视图"。
func FromSQLite(rows []SQLiteRow) *Result {
	root := &Node{Kind: "query", Title: "查询计划"}

	nodes := make(map[int64]*Node, len(rows))
	parentOf := make(map[int64]int64, len(rows))
	order := make([]int64, 0, len(rows))

	for _, r := range rows {
		detail := strings.TrimSpace(r.Detail)
		n := &Node{
			Kind:  sqliteKind(detail),
			Title: sqliteTitle(detail),
			Sub:   detail,
			Rows:  "-",
		}
		n.Flags = sqliteFlags(detail)
		n.Details = []KV{
			{K: "计划行", V: detail},
			{K: "节点 ID", V: itoa(r.ID)},
		}
		nodes[r.ID] = n
		parentOf[r.ID] = r.Parent
		order = append(order, r.ID)
	}

	for _, id := range order {
		p := parentOf[id]
		if p == 0 {
			root.Children = append(root.Children, nodes[id])
			continue
		}
		if parent, ok := nodes[p]; ok {
			parent.Children = append(parent.Children, nodes[id])
		} else {
			root.Children = append(root.Children, nodes[id])
		}
	}

	res := &Result{
		Driver: "sqlite",
		Root:   root,
		Notes:  []string{"SQLite 的 EXPLAIN QUERY PLAN 只提供访问路径，不含成本与行数估算，因此不显示成本占比。"},
	}
	res.Finalize()
	return res
}

func sqliteKind(detail string) string {
	up := strings.ToUpper(detail)
	switch {
	case strings.HasPrefix(up, "SCAN"):
		return "scan"
	case strings.HasPrefix(up, "SEARCH"):
		return "index"
	case strings.HasPrefix(up, "USE TEMP B-TREE"):
		return "sort"
	case strings.HasPrefix(up, "COMPOUND QUERY"):
		return "union"
	case strings.HasPrefix(up, "MATERIALIZE"):
		return "materialize"
	default:
		return "other"
	}
}

func sqliteTitle(detail string) string {
	fields := strings.Fields(detail)
	if len(fields) >= 2 {
		switch strings.ToUpper(fields[0]) {
		case "SCAN", "SEARCH", "MATERIALIZE":
			return fields[1]
		}
	}
	if len(fields) == 0 {
		return "计划节点"
	}
	if len(detail) > 40 {
		return detail[:40] + "…"
	}
	return detail
}

func sqliteFlags(detail string) []string {
	up := strings.ToUpper(detail)
	var flags []string
	if strings.HasPrefix(up, "SCAN") {
		if strings.Contains(up, "USING COVERING INDEX") {
			flags = append(flags, "覆盖索引")
		} else if strings.Contains(up, "USING INDEX") {
			flags = append(flags, "全索引扫描")
		} else {
			flags = append(flags, "全表扫描")
		}
	}
	if strings.HasPrefix(up, "SEARCH") {
		flags = append(flags, "索引查找")
	}
	if strings.Contains(up, "TEMP B-TREE") {
		flags = append(flags, "临时 B 树")
	}
	if strings.Contains(up, "SUBQUERY") || strings.Contains(up, "CO-ROUTINE") {
		flags = append(flags, "子查询")
	}
	return flags
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
