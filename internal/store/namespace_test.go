package store

// 指定默认库 / 模式：让"不写库名"的 SQL 能落到用户选中的库/模式上。
//
// 真机用例需要预先建好目标库/模式（脚本见注释），没有就 skip：
//
//	MySQL : CREATE DATABASE planlens_alt ... CREATE TABLE alt_orders
//	PG    : CREATE SCHEMA alt ... CREATE TABLE alt.alt_orders
//
//	go test ./internal/store -run Namespace -v
//	（需设置 PLANLENS_MYSQL_LIVE / PLANLENS_PG_LIVE）

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sql-plan-viewer/internal/plan"
)

func namespaceSession(t *testing.T, cfg Config) *Session {
	t.Helper()
	sess, err := Open(cfg)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	return sess
}

func treeHas(n *plan.Node, sub string) bool {
	if n == nil {
		return false
	}
	if strings.Contains(n.Title, sub) || strings.Contains(n.Sub, sub) {
		return true
	}
	for _, c := range n.Children {
		if treeHas(c, sub) {
			return true
		}
	}
	return false
}

func TestNamespaceWithDatabase(t *testing.T) {
	cfg := Config{Driver: "mysql", Database: "planlens_om"}
	if got := cfg.WithDatabase("planlens_alt").Database; got != "planlens_alt" {
		t.Fatalf("WithDatabase 没改库名，得到 %q", got)
	}
	if cfg.Database != "planlens_om" {
		t.Fatal("WithDatabase 不应改动原 Config")
	}
}

func TestNamespaceSQLiteUnsupported(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "ns.db")

	// 先建一个真库，只读模式才能打开
	w, err := sql.Open("sqlite", "file:"+filepath.ToSlash(file))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	w.Close()

	sess := namespaceSession(t, Config{Driver: "sqlite", File: file})
	defer sess.Close()

	if err := sess.UseSearchPath(context.Background(), "main"); err != ErrNamespaceUnsupported {
		t.Fatalf("SQLite 应返回不支持，实际 %v", err)
	}
	if sess.Namespace() != "main" {
		t.Fatalf("SQLite 命名空间应为 main，实际 %q", sess.Namespace())
	}
}

// MySQL：换个库重连后，不写库名的表名要能直接解析过去。
func TestMySQLNamespaceSwitchLive(t *testing.T) {
	if os.Getenv("PLANLENS_MYSQL_LIVE") == "" {
		t.Skip("未设置 PLANLENS_MYSQL_LIVE，跳过")
	}
	base := mysqlLiveSession(t)
	defer base.Close()

	if got := base.Namespace(); got != base.Config().Database {
		t.Fatalf("MySQL 命名空间应等于库名，得到 %q", got)
	}

	cfg := base.Config().WithDatabase("planlens_alt")
	alt := namespaceSession(t, cfg)
	defer alt.Close()

	ctx := context.Background()
	info, err := alt.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Namespace != "planlens_alt" || info.Database != "planlens_alt" {
		t.Fatalf("Info 里的库名不对: namespace=%q database=%q", info.Namespace, info.Database)
	}

	// 关键点：SQL 里一个库名都没写
	res, err := alt.Explain(ctx, "SELECT id, amount FROM alt_orders WHERE amount > 100", false)
	if err != nil {
		t.Fatalf("切库后不带库名的 SQL 失败: %v", err)
	}
	if !treeHas(res.Root, "alt_orders") {
		t.Fatalf("计划里找不到 alt_orders")
	}
	t.Logf("MySQL 切到 %s：%s 解析成功，总成本 %.2f", info.Namespace, "alt_orders", res.TotalCost)
}

// PG：换 search_path 后，不带模式名的表名要能解析到 alt。
func TestPGNamespaceSwitchLive(t *testing.T) {
	if os.Getenv("PLANLENS_PG_LIVE") == "" {
		t.Skip("未设置 PLANLENS_PG_LIVE，跳过")
	}
	sess := pgLiveSession(t)
	defer sess.Close()

	ctx := context.Background()
	if got := sess.Namespace(); got == "" {
		t.Fatal("PG 命名空间不应为空")
	}
	before := sess.Namespace()

	if err := sess.UseSearchPath(ctx, "alt"); err != nil {
		t.Fatalf("切 search_path 失败: %v", err)
	}
	if got := sess.Namespace(); got != "alt" {
		t.Fatalf("切成 alt 后 Namespace 应为 alt，实际 %q", got)
	}

	res, err := sess.Explain(ctx, "SELECT id, amount FROM alt_orders WHERE amount > 100", false)
	if err != nil {
		t.Fatalf("切模式后不带模式名的 SQL 失败: %v", err)
	}
	if !treeHas(res.Root, "alt_orders") {
		t.Fatalf("计划里找不到 alt_orders")
	}
	t.Logf("PG 切到模式 alt：alt_orders 解析成功，总成本 %.2f", res.TotalCost)

	// 切回去，原库的表照旧可用
	if err := sess.UseSearchPath(ctx, before); err != nil {
		t.Fatalf("切回 %s 失败: %v", before, err)
	}
	if _, err := sess.Explain(ctx, "SELECT order_id FROM om_order WHERE order_id > 10", false); err != nil {
		t.Fatalf("切回后 om_order 不可用: %v", err)
	}
}

// PG 的模式名要挡住引号/分号这类能逃出标识符的东西。
func TestPGSchemaNameRejected(t *testing.T) {
	if os.Getenv("PLANLENS_PG_LIVE") == "" {
		t.Skip("未设置 PLANLENS_PG_LIVE，跳过")
	}
	sess := pgLiveSession(t)
	defer sess.Close()
	for _, bad := range []string{"alt\"; DROP SCHEMA alt", "a;b", "", "  "} {
		if err := sess.UseSearchPath(context.Background(), bad); err == nil {
			t.Fatalf("非法模式名 %q 应被拒绝", bad)
		}
	}
}
