package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// 建一个真实的 SQLite 库，然后用只读方式连上去，
// 验证：元数据能读到、EXPLAIN 能出计划、写入会被文件层直接拒绝。
func TestSQLiteReadOnlyFlow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.db")

	w, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, city TEXT)`,
		`CREATE TABLE orders (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL, amount REAL, status TEXT, created_at TEXT)`,
		`CREATE INDEX idx_orders_user ON orders(user_id)`,
		`CREATE INDEX idx_orders_status ON orders(status)`,
		`INSERT INTO users (id, name, city) VALUES (1,'张三','南京'),(2,'李四','常州')`,
		`INSERT INTO orders (id, user_id, amount, status, created_at)
		 VALUES (1,1,99.5,'PAID','2026-01-01'),(2,1,20,'NEW','2026-01-02'),(3,2,300,'PAID','2026-01-03')`,
		// 视图：用来验证"复制表结构"对视图也能拿到定义
		`CREATE VIEW v_paid_orders AS SELECT id, user_id, amount FROM orders WHERE status = 'PAID'`,
	}
	for _, s := range stmts {
		if _, err := w.Exec(s); err != nil {
			t.Fatalf("准备数据失败: %v", err)
		}
	}
	w.Close()

	sess, err := Open(Config{Driver: "sqlite", File: path})
	if err != nil {
		t.Fatalf("只读连接失败: %v", err)
	}
	defer sess.Close()

	// 第一层验证：文件以只读方式打开，写操作应立刻失败
	if _, err := sess.db.Exec(`INSERT INTO users (id, name) VALUES (99, 'x')`); err == nil {
		t.Fatal("只读连接不应允许 INSERT")
	}

	ctx := context.Background()

	schemas, err := sess.Schemas(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(schemas) != 1 || schemas[0].Name != "main" || schemas[0].Tables != 3 {
		t.Errorf("schema 读取异常: %+v", schemas)
	}

	tables, err := sess.Tables(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 3 {
		t.Errorf("表数量异常（含 1 个视图）: %d", len(tables))
	}

	detail, err := sess.Detail(ctx, "main", "orders")
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Columns) != 5 {
		t.Errorf("列数量异常: %d", len(detail.Columns))
	}
	if len(detail.Indexes) != 2 {
		t.Errorf("索引数量异常: %d", len(detail.Indexes))
	}
	if detail.DDL == "" {
		t.Error("应能读取到建表语句")
	}

	// 视图也要能给"复制表结构"一份可粘贴的定义
	vdetail, err := sess.Detail(ctx, "main", "v_paid_orders")
	if err != nil {
		t.Fatalf("视图读取失败: %v", err)
	}
	if !strings.Contains(strings.ToUpper(vdetail.DDL), "CREATE VIEW") {
		t.Errorf("视图应拿到 CREATE VIEW，实际: %q", vdetail.DDL)
	}
	if len(vdetail.Columns) != 3 {
		t.Errorf("视图列数量异常: %d", len(vdetail.Columns))
	}

	res, err := sess.Explain(ctx, "SELECT * FROM orders WHERE user_id = 1 ORDER BY amount DESC", false)
	if err != nil {
		t.Fatalf("EXPLAIN 失败: %v", err)
	}
	if res.Root == nil || len(res.Root.Children) == 0 {
		t.Fatal("计划树为空")
	}
	if res.ExplainSQL != "EXPLAIN QUERY PLAN SELECT * FROM orders WHERE user_id = 1 ORDER BY amount DESC" {
		t.Errorf("EXPLAIN 语句拼接异常: %s", res.ExplainSQL)
	}

	// 实测模式：SQLite 拿不到逐节点行数，但应给出整条查询的真实返回行数
	an, err := sess.Explain(ctx, "SELECT * FROM orders WHERE user_id = 1", true)
	if err != nil {
		t.Fatalf("实测模式失败: %v", err)
	}
	if !an.Analyzed {
		t.Error("实测模式应标记 Analyzed")
	}
	if an.Root == nil || !an.Root.HasActual {
		t.Error("实测模式应带回真实行数")
	}
	if len(an.Notes) == 0 {
		t.Error("实测模式应说明 SQLite 的能力边界")
	}
}
