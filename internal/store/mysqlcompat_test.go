package store

import (
	"errors"
	"fmt"
	"testing"

	mysqldrv "github.com/go-sql-driver/mysql"
)

// MySQL 的实测能力完全取决于服务器版本，这组用例把判断逻辑钉死。
func TestMySQLAnalyzeCapability(t *testing.T) {
	cases := []struct {
		version string
		want    analyzeCap
	}{
		// 用户真实环境：5.7 系列一律没有 EXPLAIN ANALYZE
		{"5.7.17-log", capTotalRows},
		{"5.7.44", capTotalRows},
		{"5.6.51", capTotalRows},
		{"5.5.5-10.3.39-MariaDB", capTotalRows},
		// 8.0.18 是分界线
		{"8.0.17", capTotalRows},
		{"8.0.18", capNodeLevel},
		{"8.0.32", capNodeLevel},
		{"8.4.0", capNodeLevel},
		{"9.1.0", capNodeLevel},
		{"8.0.32-0ubuntu0.22.04.2", capNodeLevel},
		// 伪装成 5.7.x 但支持 EXPLAIN ANALYZE 的分布式库
		{"5.7.25-TiDB-v6.5.0", capNodeLevel},
		{"5.7.25-OceanBase_CE-v4.1.0.0", capNodeLevel},
		// 版本拿不到 → 先试再说
		{"", capNodeLevel},
	}
	for _, c := range cases {
		if got := mysqlAnalyzeCapability(c.version); got != c.want {
			t.Errorf("version %q: got %v, want %v", c.version, got, c.want)
		}
	}
}

func TestParseMySQLVersion(t *testing.T) {
	major, minor, patch, fam := parseMySQLVersion("5.7.17-log")
	if major != 5 || minor != 7 || patch != 17 || fam != famMySQL {
		t.Errorf("5.7.17-log 解析错误: %d.%d.%d fam=%v", major, minor, patch, fam)
	}

	major, minor, patch, fam = parseMySQLVersion("5.5.5-10.5.8-MariaDB-1:10.5.8+maria~focal")
	if major != 10 || minor != 5 || patch != 8 || fam != famMariaDB {
		t.Errorf("MariaDB 解析错误: %d.%d.%d fam=%v", major, minor, patch, fam)
	}
}

// 5.7 收到 EXPLAIN ANALYZE 时抛的就是这个错，必须能被识别成"不支持该语法"，
// 而不是被当成用户 SQL 写错。
func TestIsAnalyzeUnsupported(t *testing.T) {
	syntaxErr := &mysqldrv.MySQLError{
		Number:  1064,
		Message: "You have an error in your SQL syntax; check the manual ... near 'ANALYZE SELECT 1' at line 1",
	}
	if !isAnalyzeUnsupported(syntaxErr) {
		t.Error("1064 应识别为不支持 EXPLAIN ANALYZE")
	}
	if !isAnalyzeUnsupported(fmt.Errorf("查询失败: %w", syntaxErr)) {
		t.Error("包了一层的错误也应识别")
	}

	// 超时、权限之类的问题不能被误判成"语法不支持"，否则会悄悄降级
	if isAnalyzeUnsupported(errors.New("context deadline exceeded")) {
		t.Error("超时不应识别为不支持")
	}
	if isAnalyzeUnsupported(&mysqldrv.MySQLError{Number: 1142, Message: "SELECT command denied"}) {
		t.Error("权限错误不应识别为不支持")
	}
	if isAnalyzeUnsupported(nil) {
		t.Error("nil 不应识别为不支持")
	}
}

// 降级时用 COUNT 数总行数，必须把用户 SQL 原样塞进子查询，
// 只去掉行尾分号（不去掉会被 MySQL 当成多语句）。
func TestBuildCountSQL(t *testing.T) {
	got := buildCountSQL("SELECT id FROM t WHERE a = 1;  ")
	want := "SELECT COUNT(*) FROM (SELECT id FROM t WHERE a = 1) AS _planlens_rows"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}

	// 带 LIMIT 的语句要保留 LIMIT，行数才是"真实返回的行数"
	got = buildCountSQL("SELECT * FROM t ORDER BY x LIMIT 20")
	if got != "SELECT COUNT(*) FROM (SELECT * FROM t ORDER BY x LIMIT 20) AS _planlens_rows" {
		t.Errorf("LIMIT 语句包装错误: %s", got)
	}

	// CTE 在 MySQL 8 允许出现在子查询开头，括号不能被吃掉
	got = buildCountSQL("WITH x AS (SELECT 1) SELECT * FROM x")
	if got != "SELECT COUNT(*) FROM (WITH x AS (SELECT 1) SELECT * FROM x) AS _planlens_rows" {
		t.Errorf("CTE 包装错误: %s", got)
	}
}
