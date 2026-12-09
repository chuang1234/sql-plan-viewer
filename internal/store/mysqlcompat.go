package store

// MySQL 的实测（逐节点真实行数）只能靠 EXPLAIN ANALYZE，而它是 MySQL 8.0.18
// 才引入的语法。5.7 及更早的服务器收到 "EXPLAIN ANALYZE ..." 会直接抛
// Error 1064 (42000)：near 'ANALYZE SELECT ...'。
//
// 这里不做"版本满足就假定能跑"的单向判断——被 ProxySQL / TiDB / OceanBase
// 之类中间层挡在前面时，版本号并不可信。策略是：
//   1. 版本明确不支持（且不是仿 MySQL 协议的分布式库）→ 直接走降级，省一次往返；
//   2. 其余情况照样先试 EXPLAIN ANALYZE，报语法错再降级。
// 降级后的能力是"估算计划 + 整条查询的真实返回行数"，够用且不骗人。

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"

	"sql-plan-viewer/internal/plan"
)

// analyzeCap 表示该服务器能做到哪种程度的"实测"。
type analyzeCap int

const (
	capNodeLevel analyzeCap = iota // 逐节点实际行数（EXPLAIN ANALYZE）
	capTotalRows                   // 只有整条查询的真实返回行数
)

// minAnalyzeMajor/minor/patch 是 EXPLAIN ANALYZE 的起始版本 8.0.18。
const (
	minAnalyzeMajor = 8
	minAnalyzeMinor = 0
	minAnalyzePatch = 18
)

// sqlFamily 用来区分"真 MySQL"和"说自己像 MySQL 的其它库"。
type sqlFamily int

const (
	famMySQL sqlFamily = iota
	famMariaDB
	famTiDB
	famOceanBase
	famOther
)

// parseMySQLVersion 从 VERSION() 的字符串里取出 (major, minor, patch) 与厂商。
// 形如：
//
//	5.7.17-log
//	8.0.32
//	8.0.32-0ubuntu0.22.04.2
//	10.5.8-MariaDB-1:10.5.8+maria~focal
//	5.7.25-TiDB-v6.5.0-serverless
//	5.7.25-OceanBase_CE-v4.1.0.0
func parseMySQLVersion(v string) (major, minor, patch int, fam sqlFamily) {
	low := strings.ToLower(v)
	switch {
	case strings.Contains(low, "mariadb"):
		fam = famMariaDB
	case strings.Contains(low, "tidb"):
		fam = famTiDB
	case strings.Contains(low, "oceanbase"):
		fam = famOceanBase
	case low == "":
		fam = famOther
	default:
		fam = famMySQL
	}

	// 版本号在字符串最前面；MariaDB 的 10.5.8 前面还可能有 "5.5.5-" 前缀，
	// 那种是复制协议的伪装前缀，真版本在 "5.5.5-" 之后。
	if fam == famMariaDB {
		if rest, ok := strings.CutPrefix(low, "5.5.5-"); ok {
			low = rest
		}
	}

	num := low
	for len(num) > 0 && (num[0] < '0' || num[0] > '9') {
		num = num[1:]
	}
	if num == "" {
		return 0, 0, 0, fam
	}
	parts := strings.SplitN(num, ".", 3)
	get := func(i int) int {
		if i >= len(parts) {
			return 0
		}
		digits := parts[i]
		end := 0
		for end < len(digits) && digits[end] >= '0' && digits[end] <= '9' {
			end++
		}
		n, err := strconv.Atoi(digits[:end])
		if err != nil {
			return 0
		}
		return n
	}
	return get(0), get(1), get(2), fam
}

// mysqlAnalyzeCapability 判断能不能直接发 EXPLAIN ANALYZE。
// 返回 false 时调用方可以省掉一次注定失败的网络往返；
// 返回 true 也不代表一定成功（中间层可能改写 SQL），所以调用方仍需兜底。
func mysqlAnalyzeCapability(version string) analyzeCap {
	major, minor, patch, fam := parseMySQLVersion(version)

	switch fam {
	case famTiDB, famOceanBase:
		// 这两家都实现了 EXPLAIN ANALYZE，版本号却伪装成 5.7.x
		return capNodeLevel
	case famMariaDB:
		// MariaDB 至今没有 EXPLAIN ANALYZE（只有 ANALYZE FORMAT=JSON，语义不同）
		return capTotalRows
	case famOther:
		// 版本号拿不到，只能试
		return capNodeLevel
	}

	if major > minAnalyzeMajor {
		return capNodeLevel
	}
	if major == minAnalyzeMajor {
		if minor > minAnalyzeMinor {
			return capNodeLevel
		}
		if minor == minAnalyzeMinor && patch >= minAnalyzePatch {
			return capNodeLevel
		}
	}
	return capTotalRows
}

// isAnalyzeUnsupported 判断"EXPLAIN ANALYZE 失败"是不是因为服务器不认识这个语法。
// 5.7 的报错长这样：
//
//	Error 1064 (42000): You have an error in your SQL syntax; ...
//	... right syntax to use near 'ANALYZE SELECT ...' at line 1
func isAnalyzeUnsupported(err error) bool {
	if err == nil {
		return false
	}
	var me *mysqldrv.MySQLError
	if errors.As(err, &me) {
		switch me.Number {
		case 1064, 1065, 1235: // 语法错 / 空查询 / 该版本不支持
			return true
		}
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "syntax") {
		return true
	}
	return strings.Contains(msg, "not supported") && strings.Contains(msg, "explain")
}

// buildCountSQL 把用户的 SELECT 包一层，让服务器自己数总行数。
// 好处是不用把整批结果拉到客户端；LIMIT 也会被正确保留在子查询里。
func buildCountSQL(sqlText string) string {
	s := strings.TrimSpace(sqlText)
	for strings.HasSuffix(s, ";") {
		s = strings.TrimSpace(strings.TrimSuffix(s, ";"))
	}
	return "SELECT COUNT(*) FROM (" + s + ") AS _planlens_rows"
}

// mysqlExplainEstimate 走 EXPLAIN FORMAT=JSON，拿到的是纯估算计划。
func (s *Session) mysqlExplainEstimate(ctx context.Context, sqlText string, start time.Time) (*plan.Result, error) {
	explainSQL := "EXPLAIN FORMAT=JSON " + sqlText
	var raw string
	if err := s.db.QueryRowContext(ctx, explainSQL).Scan(&raw); err != nil {
		return nil, err
	}
	doc, err := decodeJSON(raw)
	if err != nil {
		return nil, err
	}
	res, err := plan.FromMySQL(doc)
	if err != nil {
		return nil, err
	}
	res.ExplainSQL = explainSQL
	res.Raw = raw
	res.ElapsedMs = time.Since(start).Milliseconds()
	return res, nil
}

// mysqlAnalyzeCompat 是 MySQL 的实测入口：
// 能跑 EXPLAIN ANALYZE 就跑（逐节点真实行数），
// 不能跑就退成"估算计划 + 整条查询的真实返回行数"，并把原因写进说明。
func (s *Session) mysqlAnalyzeCompat(ctx context.Context, sqlText string, start time.Time) (*plan.Result, error) {
	if mysqlAnalyzeCapability(s.version) == capNodeLevel {
		res, err := s.mysqlAnalyze(ctx, sqlText, start)
		if err == nil {
			return res, nil
		}
		if !isAnalyzeUnsupported(err) {
			return nil, err
		}
		// 服务器不认这个语法，落到降级分支
	}

	res, err := s.mysqlExplainEstimate(ctx, sqlText, start)
	if err != nil {
		// 连普通 EXPLAIN 都失败，说明是用户 SQL 本身的问题，
		// 这时报这个错比报 "ANALYZE 语法错误" 更准确。
		return nil, err
	}

	res.Analyzed = true
	res.Notes = append(res.Notes, fmt.Sprintf(
		"当前 MySQL 版本 %s 不支持 EXPLAIN ANALYZE（该语法从 8.0.18 起才有），"+
			"因此无法给出逐节点的实际行数。下面显示的是优化器估算值。",
		s.version))

	// 逐节点实际行数拿不到，但"这条查询到底返回多少行"是可以真实测到的。
	countSQL := buildCountSQL(sqlText)
	var count int64
	if err := s.db.QueryRowContext(ctx, countSQL).Scan(&count); err != nil {
		res.Notes = append(res.Notes, "真实返回行数未能测得："+err.Error())
		return res, nil
	}

	res.ExecMs = float64(time.Since(start).Milliseconds())
	if res.Root != nil {
		res.Root.HasActual = true
		res.Root.ActualRows = float64(count)
		res.Root.Rows = fmt.Sprintf("%s → %s", plan.FormatRows(res.Root.EstRows), plan.FormatRows(float64(count)))
		// 根节点本身不在计划里，估算行数一直是 0，界面上就成了"0 → 20"这种没信息的读法。
		// 计划树里最大的累计估算行数就是整条语句的估算产出（TOP-N 的 LIMIT 也盖在它下面），
		// 借它来填，才能看出偏差方向。
		if res.Root.EstRows == 0 {
			est := maxEstRows(res.Root)
			if est > 0 {
				res.Root.EstRows = est
				res.Root.Rows = fmt.Sprintf("%s → %s", plan.FormatRows(est), plan.FormatRows(float64(count)))
				res.Root.RowRatio = float64(count) / est
				// 降级模式下这是唯一的偏差证据，挂到根节点上，界面上不至于"树上写着 29.4K，
				// 下面诊断却说一切正常"。
				if res.Root.RowRatio <= 0.1 || res.Root.RowRatio >= 10 {
					res.Root.Flags = append(res.Root.Flags, "估算偏差 "+plan.RatioLabel(res.Root.RowRatio))
				}
			}
		}
	}
	res.Notes = append(res.Notes, fmt.Sprintf(
		"已真实执行一次查询以统计返回行数：%d 行（耗时 %.0f ms）。"+
			"节点级的估算偏差无法据此判断，请看根节点的对比。",
		count, res.ExecMs))
	return res, nil
}

// maxEstRows 返回计划树里最大的估算行数（不含根节点自己）。
func maxEstRows(n *plan.Node) float64 {
	if n == nil {
		return 0
	}
	best := 0.0
	for _, c := range n.Children {
		if c.EstRows > best {
			best = c.EstRows
		}
		if sub := maxEstRows(c); sub > best {
			best = sub
		}
	}
	return best
}
