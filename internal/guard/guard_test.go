package guard

import "testing"

func TestInspectAllowsReadOnly(t *testing.T) {
	allowed := []string{
		"SELECT * FROM orders",
		"select id, name from users where status = 'delete'",
		"WITH recent AS (SELECT * FROM orders WHERE created_at > now()) SELECT * FROM recent",
		"(SELECT 1) UNION (SELECT 2)",
		"SELECT * FROM t;",
		"-- 注释里写 drop table 也没关系\nSELECT 1",
		"SELECT `delete` FROM t",
		"select count(*) from t where remark = 'update alter drop'",
	}
	for _, sql := range allowed {
		rep := Inspect(sql)
		if !rep.Allowed {
			t.Errorf("应当放行却拒绝了: %q，原因: %s", sql, rep.Reason)
		}
	}
}

func TestInspectRejectsWrites(t *testing.T) {
	denied := []string{
		"UPDATE users SET name = 'x'",
		"DELETE FROM users",
		"INSERT INTO users VALUES (1)",
		"DROP TABLE users",
		"ALTER TABLE users ADD COLUMN a int",
		"TRUNCATE TABLE users",
		"CREATE INDEX idx ON users(id)",
		"SELECT * FROM t; DROP TABLE t",
		"SELECT * FROM t INTO OUTFILE '/tmp/a.txt'",
		"WITH x AS (DELETE FROM t RETURNING *) SELECT * FROM x",
		"SELECT nextval('order_seq')",
		"SELECT * FROM t FOR UPDATE",
		"SELECT * FROM t FOR SHARE",
		"EXPLAIN SELECT * FROM t",
		"SHOW TABLES",
		"/*! DROP TABLE t */ SELECT 1",
		"SELECT pg_terminate_backend(123)",
		"SELECT * FROM t WHERE a = 1 /* 未闭合",
	}
	for _, sql := range denied {
		rep := Inspect(sql)
		if rep.Allowed {
			t.Errorf("应当拒绝却放行了: %q", sql)
		}
		if rep.Reason == "" {
			t.Errorf("拒绝时缺少原因说明: %q", sql)
		}
	}
}

func TestInspectStatementType(t *testing.T) {
	if rep := Inspect("SELECT 1"); rep.Statement != "SELECT" {
		t.Errorf("语句类型识别错误: %s", rep.Statement)
	}
	if rep := Inspect("WITH a AS (SELECT 1) SELECT * FROM a"); rep.Statement != "WITH" {
		t.Errorf("WITH 识别错误: %s", rep.Statement)
	}
}

func TestInspectChecksAreComplete(t *testing.T) {
	rep := Inspect("SELECT * FROM t")
	if len(rep.Checks) == 0 {
		t.Fatal("校验结果应包含逐项检查明细")
	}
	for _, c := range rep.Checks {
		if !c.OK {
			t.Errorf("正常语句不应出现失败项: %s", c.Label)
		}
	}
}
