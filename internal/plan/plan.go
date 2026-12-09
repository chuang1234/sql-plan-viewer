// Package plan 把各家数据库的执行计划归一化成同一棵可渲染的树。
//
// 归一化的意义在于：界面只需要认一种数据结构，后续换库、加库都不用改前端。
// 每个节点保留"自身独占成本"（exclusive cost），这样成本占比可以直接相加，
// 一眼看出钱花在哪一步。
package plan

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// KV 是详情面板里的一行键值。
type KV struct {
	K string `json:"k"`
	V string `json:"v"`
}

// Node 是归一化后的执行计划节点。
type Node struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"` // query|scan|index|join|sort|group|union|materialize|other
	Title     string   `json:"title"`
	Sub       string   `json:"sub"`
	Rows      string   `json:"rows"`
	Cost      float64  `json:"cost"`      // 自身独占成本
	CostShare float64  `json:"costShare"` // 占全局成本比例 0~1
	Flags     []string `json:"flags"`
	Details   []KV     `json:"details"`
	Children  []*Node  `json:"children"`
	Depth     int      `json:"depth"`
	Seq       int      `json:"seq"` // 叶子节点的执行顺序

	// 以下字段只有 EXPLAIN ANALYZE 才有值，用于"估算 vs 实际"对照。
	EstRows    float64 `json:"estRows"`    // 优化器估算的行数
	ActualRows float64 `json:"actualRows"` // 实际产出总行数（已乘 loops）
	HasActual  bool    `json:"hasActual"`
	ActualMs   float64 `json:"actualMs"` // 自身独占耗时（已乘 loops）
	Loops      float64 `json:"loops"`    // 该节点被执行的次数
	RowRatio   float64 `json:"rowRatio"` // 实际 / 估算，>1 表示低估
}

// Result 是一次 EXPLAIN 的完整产物。
type Result struct {
	Driver     string   `json:"driver"`
	ExplainSQL string   `json:"explainSql"`
	Root       *Node    `json:"root"`
	Raw        string   `json:"raw"`
	TotalCost  float64  `json:"totalCost"`
	ElapsedMs  int64    `json:"elapsedMs"`
	Notes      []string `json:"notes"`
	Analyzed   bool     `json:"analyzed"` // 是否包含真实执行数据（EXPLAIN ANALYZE）
	ExecMs     float64  `json:"execMs"`   // 数据库报告的语句实际执行耗时
}

// Finalize 补齐 ID、层级、执行顺序和成本占比。
func (r *Result) Finalize() {
	if r.Root == nil {
		return
	}
	seq := 0
	var walk func(n *Node, depth int, path string)
	walk = func(n *Node, depth int, path string) {
		n.Depth = depth
		n.ID = path
		if len(n.Children) == 0 {
			seq++
			n.Seq = seq
		}
		if r.TotalCost > 0 {
			n.CostShare = n.Cost / r.TotalCost
			if n.CostShare < 0 {
				n.CostShare = 0
			}
			if n.CostShare > 1 {
				n.CostShare = 1
			}
		}
		// 偏差倍数统一在这里算，避免各家解析器重复实现口径。
		if n.HasActual && n.EstRows > 0 {
			n.RowRatio = n.ActualRows / n.EstRows
		}
		for i, c := range n.Children {
			walk(c, depth+1, fmt.Sprintf("%s-%d", path, i))
		}
	}
	walk(r.Root, 0, "n")
}

// ---- 取值小工具：MySQL 会把数字写成字符串，PG 写成数字，这里统一 ----

func num(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case float32:
		return float64(t)
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case json_Number:
		f, _ := t.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f
	}
	return 0
}

func text(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "true"
		}
		return "false"
	case json_Number:
		return t.String()
	}
	return ""
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true") || t == "1"
	case float64:
		return t != 0
	}
	return false
}

// json_Number 避免直接依赖 encoding/json 的具体实现，同时兼容 UseNumber 场景。
type json_Number interface {
	Float64() (float64, error)
	String() string
}

func appendDetail(dst []KV, k, v string) []KV {
	if strings.TrimSpace(v) == "" {
		return dst
	}
	return append(dst, KV{K: k, V: v})
}

// sortDetails 让详情面板的字段顺序稳定（按预置优先级，其次字母序）。
func sortDetails(details []KV, priority []string) {
	rank := make(map[string]int, len(priority))
	for i, k := range priority {
		rank[k] = i
	}
	sort.SliceStable(details, func(i, j int) bool {
		ri, iok := rank[details[i].K]
		rj, jok := rank[details[j].K]
		switch {
		case iok && jok:
			return ri < rj
		case iok:
			return true
		case jok:
			return false
		}
		return details[i].K < details[j].K
	})
}

// rowRatioOf 返回 实际/估算。任一侧为 0 时返回 0，表示无法比较。
func rowRatioOf(est, actual float64) float64 {
	if est <= 0 || actual <= 0 {
		return 0
	}
	return actual / est
}

// ratioLabel 把偏差倍数说成人话：低估 340× / 高估 12×。
func ratioLabel(ratio float64) string {
	switch {
	case ratio <= 0:
		return "-"
	case ratio >= 1 && ratio < 10:
		return fmt.Sprintf("低估 %.1f×", ratio)
	case ratio >= 10:
		return fmt.Sprintf("低估 %.0f×", ratio)
	case ratio > 0.9:
		return "基本准确"
	default:
		return fmt.Sprintf("高估 %.0f×", 1/ratio)
	}
}
