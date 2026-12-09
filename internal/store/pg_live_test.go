package store

// PostgreSQL 真机用例，通过环境变量开启：
//
//	PLANLENS_PG_LIVE=pg://127.0.0.1:5433/planlens_om
//	go test ./internal/store -run PG -v
//
// 覆盖三件事：逐节点实测、裸表 DDL、视图 DDL。
// 视图那条尤其重要——之前 PG 分支把视图也拼成 CREATE TABLE，
// 而 MySQL/SQLite 都是直接返回原始定义，三者口径必须一致。

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
)

// parseLiveTarget 只解析 pg://user@host:port/db，够测试用。
func parseLiveTarget(target string) (Config, error) {
	u, err := url.Parse(target)
	if err != nil {
		return Config{}, err
	}
	if u.Scheme != "pg" && u.Scheme != "postgres" {
		return Config{}, fmt.Errorf("只支持 pg:// 形式，实际 %q", target)
	}
	port := 5432
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			return Config{}, err
		}
		port = n
	}
	user := "postgres"
	pass := ""
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	return Config{
		Driver:   "postgres",
		Host:     u.Hostname(),
		Port:     port,
		User:     user,
		Password: pass,
		Database: strings.TrimPrefix(u.Path, "/"),
	}, nil
}

func pgLiveSession(t *testing.T) *Session {
	t.Helper()
	live := os.Getenv("PLANLENS_PG_LIVE")
	if live == "" {
		t.Skip("未设置 PLANLENS_PG_LIVE，跳过 PostgreSQL 真机用例")
	}
	cfg, err := parseLiveTarget(live)
	if err != nil {
		t.Fatalf("解析 %q 失败: %v", live, err)
	}
	sess, err := Open(cfg)
	if err != nil {
		t.Fatalf("连接 PG 失败: %v", err)
	}
	return sess
}

func TestPGNodeLevel(t *testing.T) {
	sess := pgLiveSession(t)
	defer sess.Close()
	ctx := context.Background()

	info, err := sess.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.AnalyzeMode != "node" {
		t.Errorf("PG 应报告逐节点实测能力，实际 %q", info.AnalyzeMode)
	}

	sqlText := "SELECT order_id, order_amount FROM om_order WHERE order_id BETWEEN 1 AND 100"
	res, err := sess.Explain(ctx, sqlText, true)
	if err != nil {
		t.Fatalf("PG 实测失败: %v", err)
	}
	if !res.Analyzed || res.ExecMs <= 0 {
		t.Errorf("PG 实测应带真实耗时，analyzed=%v execMs=%v", res.Analyzed, res.ExecMs)
	}
	// PG 的 Root 就是计划里的顶层节点本身（不像 MySQL 那样套一层"查询计划"），
	// 所以这里不看 Children，直接看根节点有没有实测数据。
	if res.Root == nil || !res.Root.HasActual {
		t.Fatal("根节点没有实测数据")
	}
	t.Logf("PG 总耗时 %.3f ms，根节点 %s 实际行数 %.0f", res.ExecMs, res.Root.Title, res.Root.ActualRows)
}

func TestPGDDL(t *testing.T) {
	sess := pgLiveSession(t)
	defer sess.Close()
	ctx := context.Background()

	for _, tbl := range []string{"om_order", "om_order_product", "om_order_line"} {
		d, err := sess.Detail(ctx, "public", tbl)
		if err != nil {
			t.Fatalf("%s 读取失败: %v", tbl, err)
		}
		if !strings.Contains(d.DDL, "CREATE TABLE") {
			t.Errorf("%s 应生成 CREATE TABLE，实际 %q", tbl, truncate(d.DDL, 100))
		}
		if !strings.Contains(d.DDL, "PRIMARY KEY") {
			t.Errorf("%s 的 DDL 缺主键约束", tbl)
		}
		if !strings.Contains(d.DDL, "CREATE INDEX") {
			t.Errorf("%s 的 DDL 缺二级索引", tbl)
		}
		if d.Table.Type != "TABLE" {
			t.Errorf("%s 的类型应为 TABLE，实际 %q", tbl, d.Table.Type)
		}
		t.Logf("%s: %d 列 / %d 索引 / DDL %d 字节", tbl, len(d.Columns), len(d.Indexes), len(d.DDL))
	}

	d, err := sess.Detail(ctx, "public", "v_order_summary")
	if err != nil {
		t.Fatalf("视图读取失败: %v", err)
	}
	if !strings.HasPrefix(d.DDL, "CREATE VIEW") {
		t.Errorf("视图应生成 CREATE VIEW，实际 %q", truncate(d.DDL, 160))
	}
	if d.Table.Type != "VIEW" {
		t.Errorf("视图类型应为 VIEW，实际 %q", d.Table.Type)
	}
	// 视图不能出现"凭空捏出来"的 CREATE INDEX
	if strings.Contains(d.DDL, "CREATE INDEX") && len(d.Indexes) == 0 {
		t.Error("视图 DDL 不应包含索引语句")
	}
	t.Logf("视图 DDL: %s", truncate(strings.ReplaceAll(d.DDL, "\n", " "), 160))
}
