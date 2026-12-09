package store

// 把一次真实分析的结果导出成 JSON，供离线渲染界面用（不依赖桌面输入注入）。
//
//	PLANLENS_MYSQL_LIVE=127.0.0.1:3307/planlens_om \
//	PLANLENS_DUMP_OUT=...\my57.json PLANLENS_FAKE_VERSION=5.7.17-log \
//	go test ./internal/store -run Dump -v

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"sql-plan-viewer/internal/advise"
	"sql-plan-viewer/internal/guard"
)

func TestMySQLLiveDumpJSON(t *testing.T) {
	out := os.Getenv("PLANLENS_DUMP_OUT")
	if out == "" {
		t.Skip("未设置 PLANLENS_DUMP_OUT，跳过导出")
	}
	sqlText := os.Getenv("PLANLENS_DUMP_SQL")
	if sqlText == "" {
		sqlText = "SELECT ORDER_ID, CUST_NAME, ORDER_AMOUNT, ORDER_DATE FROM om_order WHERE STATE = 'S' ORDER BY ORDER_DATE DESC LIMIT 20"
	}

	sess := mysqlLiveSession(t)
	defer sess.Close()

	ctx := context.Background()
	info, err := sess.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Info() 每次都会从服务器重新读版本，所以伪造版本必须放在它之后，
	// 否则会被真实版本覆盖掉。
	if v := os.Getenv("PLANLENS_FAKE_VERSION"); v != "" {
		info.Version = v
		sess.version = v
		info.AnalyzeMode, info.AnalyzeNote = sess.analyzeProfile()
	}
	res, err := sess.Explain(ctx, sqlText, true)
	if err != nil {
		t.Fatalf("explain failed: %v", err)
	}
	adv := advise.Analyze(res, sqlText)
	payload := map[string]any{
		"info":   info,
		"result": res,
		"advice": adv,
		"sql":    sqlText,
		"report": guard.Inspect(sqlText),
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("导出 %s：version=%s mode=%s execMs=%.3f 字节=%d",
		out, info.Version, info.AnalyzeMode, res.ExecMs, len(b))
}

// TestPGLiveDumpJSON 是同一个导出器在 PostgreSQL 上的版本，
// 用来给界面取证补一张"三库里另一库"的真实结果。
//
//	PLANLENS_PG_LIVE=pg://127.0.0.1:5433/planlens_om \
//	PLANLENS_FAKE_VERSION= PLANS_DUMP_PG_OUT=...\pg.json \
//	go test ./internal/store -run PGDump -v
func TestPGLiveDumpJSON(t *testing.T) {
	out := os.Getenv("PLANLENS_DUMP_PG_OUT")
	if out == "" {
		t.Skip("未设置 PLANLENS_DUMP_PG_OUT，跳过导出")
	}
	sqlText := os.Getenv("PLANLENS_DUMP_PG_SQL")
	if sqlText == "" {
		sqlText = "SELECT order_id, cust_name, order_amount, order_date FROM om_order WHERE state = 'S' ORDER BY order_date DESC LIMIT 20"
	}

	sess := pgLiveSession(t)
	defer sess.Close()

	ctx := context.Background()
	info, err := sess.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	res, err := sess.Explain(ctx, sqlText, true)
	if err != nil {
		t.Fatalf("explain failed: %v", err)
	}
	adv := advise.Analyze(res, sqlText)
	payload := map[string]any{
		"info":   info,
		"result": res,
		"advice": adv,
		"sql":    sqlText,
		"report": guard.Inspect(sqlText),
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("导出 %s：version=%s mode=%s execMs=%.3f 字节=%d",
		out, info.Version, info.AnalyzeMode, res.ExecMs, len(b))
}
