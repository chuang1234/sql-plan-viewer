package plan

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// mysqlChildOrder 决定了计划树的渲染顺序，与 MySQL 自己的 JSON 组织方式对应。
var mysqlChildOrder = []string{
	"table",
	"nested_loop",
	"ordering_operation",
	"grouping_operation",
	"duplicates_removal",
	"buffer_result",
	"windowing",
	"materialized_from_subquery",
	"union_result",
	"query_specifications",
	"attached_subqueries",
	"select_list_subqueries",
	"having_subqueries",
	"optimized_away_subqueries",
	"query_block",
}

var mysqlOpTitles = map[string]string{
	"ordering_operation":         "排序",
	"grouping_operation":         "分组",
	"duplicates_removal":         "DISTINCT 去重",
	"buffer_result":              "结果缓冲",
	"windowing":                  "窗口函数",
	"materialized_from_subquery": "物化子查询",
	"union_result":               "UNION 结果",
	"attached_subqueries":        "关联子查询",
	"select_list_subqueries":     "SELECT 列表子查询",
	"having_subqueries":          "HAVING 子查询",
	"optimized_away_subqueries":  "被优化掉的子查询",
	"query_specifications":       "UNION 分支",
}

// FromMySQL 把 EXPLAIN FORMAT=JSON 的输出转成统一模型。
func FromMySQL(doc map[string]any) (*Result, error) {
	qb, ok := doc["query_block"].(map[string]any)
	if !ok {
		return nil, errors.New("不是有效的 MySQL EXPLAIN JSON：缺少 query_block")
	}

	root := &Node{Kind: "query", Title: "查询块"}
	if v, ok := qb["select_id"]; ok {
		root.Details = appendDetail(root.Details, "select_id", text(v))
	}

	total := 0.0
	if ci, ok := qb["cost_info"].(map[string]any); ok {
		total = num(ci["query_cost"])
		root.Details = appendDetail(root.Details, "查询总成本", text(ci["query_cost"]))
	}

	root.Children = mysqlChildren(qb)

	res := &Result{Driver: "mysql", Root: root, TotalCost: total}
	res.Finalize()
	return res, nil
}

func mysqlChildren(m map[string]any) []*Node {
	out := make([]*Node, 0, 4)
	visited := make(map[string]bool, len(mysqlChildOrder))

	for _, key := range mysqlChildOrder {
		v, ok := m[key]
		if !ok {
			continue
		}
		visited[key] = true

		switch key {
		case "table":
			if sub, ok := v.(map[string]any); ok {
				out = append(out, mysqlTable(sub))
			}
		case "nested_loop", "query_specifications":
			// 这两类都是"一组并列的子块"，逐个展开
			if arr, ok := v.([]any); ok {
				for _, e := range arr {
					if em, ok := e.(map[string]any); ok {
						out = append(out, mysqlChildren(em)...)
					}
				}
			}
		case "query_block":
			if sub, ok := v.(map[string]any); ok {
				n := &Node{Kind: "query", Title: "子查询块"}
				n.Children = mysqlChildren(sub)
				out = append(out, n)
			}
		default:
			switch vv := v.(type) {
			case map[string]any:
				out = append(out, mysqlOp(key, vv))
			case []any:
				for _, e := range vv {
					if em, ok := e.(map[string]any); ok {
						out = append(out, mysqlOp(key, em))
					}
				}
			}
		}
	}

	// 兜底：不同 MySQL 版本可能多出未知字段，只要它长得像子计划就照样展开
	leftovers := make([]string, 0, 4)
	for k := range m {
		if visited[k] {
			continue
		}
		leftovers = append(leftovers, k)
	}
	sort.Strings(leftovers)
	for _, k := range leftovers {
		if v, ok := m[k].(map[string]any); ok {
			if _, hasTable := v["table"]; hasTable {
				out = append(out, mysqlChildren(v)...)
				continue
			}
			if _, hasQB := v["query_block"]; hasQB {
				out = append(out, mysqlOp(k, v))
			}
			continue
		}
		if arr, ok := m[k].([]any); ok {
			for _, e := range arr {
				em, ok := e.(map[string]any)
				if !ok {
					continue
				}
				if _, hasTable := em["table"]; hasTable {
					out = append(out, mysqlChildren(em)...)
				}
			}
		}
	}

	return out
}

func mysqlOp(key string, m map[string]any) *Node {
	title := mysqlOpTitles[key]
	if title == "" {
		title = key
	}
	n := &Node{Kind: mysqlOpKind(key), Title: title}

	if truthy(m["using_filesort"]) {
		n.Flags = append(n.Flags, "文件排序")
	}
	if truthy(m["using_temporary_table"]) {
		n.Flags = append(n.Flags, "临时表")
	}
	if truthy(m["dependent"]) {
		n.Flags = append(n.Flags, "相关子查询")
	}
	if v, ok := m["cacheable"]; ok && !truthy(v) {
		n.Flags = append(n.Flags, "不可缓存")
	}

	n.Children = mysqlChildren(m)
	return n
}

func mysqlOpKind(key string) string {
	switch key {
	case "ordering_operation", "duplicates_removal", "windowing":
		return "sort"
	case "grouping_operation":
		return "group"
	case "union_result", "query_specifications":
		return "union"
	case "materialized_from_subquery":
		return "materialize"
	case "attached_subqueries", "select_list_subqueries", "having_subqueries", "optimized_away_subqueries":
		return "other"
	}
	return "other"
}

func mysqlTable(m map[string]any) *Node {
	name := text(m["table_name"])
	access := text(m["access_type"])

	n := &Node{Kind: mysqlAccessKind(access)}
	if name == "" {
		name = "派生表"
	}
	n.Title = name
	n.Sub = mysqlAccessTitle(access)

	d := make([]KV, 0, 12)
	d = appendDetail(d, "访问方式", access)
	d = appendDetail(d, "可能索引", text(m["possible_keys"]))
	d = appendDetail(d, "实际索引", text(m["key"]))
	d = appendDetail(d, "索引长度", text(m["key_length"]))
	d = appendDetail(d, "索引列", text(m["used_key_parts"]))
	d = appendDetail(d, "关联列", text(m["ref"]))
	d = appendDetail(d, "每次扫描行数", text(m["rows_examined_per_scan"]))
	d = appendDetail(d, "产出行数", text(m["rows_produced_per_join"]))
	d = appendDetail(d, "过滤后占比", text(m["filtered"]))
	d = appendDetail(d, "过滤条件", text(m["attached_condition"]))
	d = appendDetail(d, "读取数据量", text(m["data_read_per_join"]))

	rows := num(m["rows_produced_per_join"])
	if rows == 0 {
		rows = num(m["rows_examined_per_scan"])
	}
	n.Rows = formatRows(rows)
	// 估算行数要单独留在字段上：前端画"估算 vs 实测"和偏差倍数都读它，
	// 只塞进展示字符串会导致根节点对比永远是 0 → N。
	n.EstRows = rows

	if ci, ok := m["cost_info"].(map[string]any); ok {
		n.Cost = num(ci["read_cost"]) + num(ci["eval_cost"])
		if n.Cost == 0 {
			n.Cost = num(ci["prefix_cost"])
		}
		d = appendDetail(d, "读成本", text(ci["read_cost"]))
		d = appendDetail(d, "评估成本", text(ci["eval_cost"]))
		d = appendDetail(d, "前缀成本", text(ci["prefix_cost"]))
	}

	switch access {
	case "ALL":
		n.Flags = append(n.Flags, "全表扫描")
	case "index":
		n.Flags = append(n.Flags, "全索引扫描")
	case "index_merge":
		n.Flags = append(n.Flags, "索引合并")
	}
	if truthy(m["using_index"]) {
		n.Flags = append(n.Flags, "覆盖索引")
	}
	if truthy(m["using_temporary_table"]) {
		n.Flags = append(n.Flags, "临时表")
	}
	if truthy(m["using_filesort"]) {
		n.Flags = append(n.Flags, "文件排序")
	}
	if jb := text(m["using_join_buffer"]); jb != "" {
		n.Flags = append(n.Flags, "Join 缓冲："+jb)
	}
	if f := num(m["filtered"]); access != "" && f > 0 && f < 10 {
		n.Flags = append(n.Flags, fmt.Sprintf("过滤率低 %.1f%%", f))
	}
	if ex := num(m["rows_examined_per_scan"]); ex >= 10000 {
		n.Flags = append(n.Flags, "扫描量大")
	}
	if text(m["attached_condition"]) != "" {
		n.Flags = append(n.Flags, "带过滤条件")
	}

	// 物化子查询会挂在表节点下面
	if sub, ok := m["materialized_from_subquery"].(map[string]any); ok {
		n.Kind = "materialize"
		n.Children = append(n.Children, mysqlOp("materialized_from_subquery", sub))
	}

	sortDetails(d, []string{
		"访问方式", "实际索引", "索引列", "关联列", "每次扫描行数", "产出行数",
		"过滤后占比", "过滤条件", "可能索引", "索引长度", "读取数据量",
		"读成本", "评估成本", "前缀成本",
	})
	n.Details = d
	return n
}

func mysqlAccessKind(access string) string {
	switch access {
	case "ALL":
		return "scan"
	case "index":
		return "scan"
	case "range", "ref", "eq_ref", "const", "system", "ref_or_null",
		"unique_subquery", "index_subquery", "fulltext":
		return "index"
	}
	return "scan"
}

func mysqlAccessTitle(access string) string {
	switch access {
	case "ALL":
		return "全表扫描"
	case "index":
		return "全索引扫描"
	case "range":
		return "范围扫描"
	case "ref":
		return "索引查找"
	case "eq_ref":
		return "唯一索引查找"
	case "const":
		return "常量查找"
	case "system":
		return "单行系统表"
	case "index_merge":
		return "索引合并"
	case "fulltext":
		return "全文检索"
	case "ref_or_null":
		return "索引查找（含 NULL）"
	case "unique_subquery":
		return "唯一子查询"
	case "index_subquery":
		return "索引子查询"
	case "":
		return "派生表 / 物化"
	}
	return access
}

// RatioLabel 是 ratioLabel 的导出壳，供 store 层在降级模式里给根节点补偏差标记。
func RatioLabel(ratio float64) string { return ratioLabel(ratio) }

// FormatRows 是 formatRows 的导出壳，供 store 层拼"估算 → 实测"文案时复用同一套口径。
func FormatRows(v float64) string { return formatRows(v) }

// formatRows 把行数压缩成易读形式。
func formatRows(v float64) string {
	switch {
	case v <= 0:
		return "-"
	case v >= 1e9:
		return fmt.Sprintf("%.1fB", v/1e9)
	case v >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case v >= 1e4:
		return fmt.Sprintf("%.1fK", v/1e3)
	case v >= 1000:
		return fmt.Sprintf("%.1fK", v/1e3)
	}
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d", int64(v))
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".")
}
