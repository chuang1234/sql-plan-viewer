package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"sql-plan-viewer/internal/advise"
	"sql-plan-viewer/internal/guard"
	"sql-plan-viewer/internal/plan"
	"sql-plan-viewer/internal/store"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// App 是暴露给前端的所有能力入口。
type App struct {
	ctx  context.Context
	mu   sync.Mutex
	sess *store.Session
}

// NewApp 创建应用实例。
func NewApp() *App {
	return &App{}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
}

func (a *App) shutdown(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sess != nil {
		_ = a.sess.Close()
		a.sess = nil
	}
}

// Connect 建立连接并把会话加固为只读。
func (a *App) Connect(cfg store.Config) (*store.Info, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.sess != nil {
		_ = a.sess.Close()
		a.sess = nil
	}

	sess, err := store.Open(cfg)
	if err != nil {
		return nil, err
	}
	a.sess = sess

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	return sess.Info(ctx)
}

// Disconnect 断开当前连接。
func (a *App) Disconnect() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sess == nil {
		return nil
	}
	err := a.sess.Close()
	a.sess = nil
	return err
}

// Status 返回当前连接信息，未连接时返回 nil。
func (a *App) Status() *store.Info {
	a.mu.Lock()
	sess := a.sess
	a.mu.Unlock()
	if sess == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	info, err := sess.Info(ctx)
	if err != nil {
		return nil
	}
	return info
}

// Schemas 列出库 / 模式。
func (a *App) Schemas() ([]store.Schema, error) {
	a.mu.Lock()
	sess := a.sess
	a.mu.Unlock()
	if sess == nil {
		return nil, errors.New("尚未连接数据库")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return sess.Schemas(ctx)
}

// UseDatabase 切换"不写库名时解析到哪"的默认库 / 模式。
//
// 同构库一堆时，不必在 SQL 里写 `oms_ord`.`om_order`——切到目标库后直接写表名即可。
// 只读约束不受影响：这一步只决定表名解析到哪个命名空间，本身不写数据。
func (a *App) UseDatabase(name string) (*store.Info, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.sess == nil {
		return nil, errors.New("尚未连接数据库")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("库名不能为空")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	switch a.sess.Driver() {
	case "mysql":
		// DSN 里带库名是最干净的切法：不用赌 USE 会不会被连接重建冲掉。
		cfg := a.sess.Config().WithDatabase(name)
		sess, err := store.Open(cfg)
		if err != nil {
			return nil, err
		}
		old := a.sess
		a.sess = sess
		_ = old.Close()
		return sess.Info(ctx)

	case "postgres":
		// 库名不能改（换库要另开连接），只能换 search_path
		if err := a.sess.UseSearchPath(ctx, name); err != nil {
			return nil, err
		}
		return a.sess.Info(ctx)
	}
	return nil, store.ErrNamespaceUnsupported
}

// Tables 列出表与视图。
func (a *App) Tables(schema string) ([]store.Table, error) {
	a.mu.Lock()
	sess := a.sess
	a.mu.Unlock()
	if sess == nil {
		return nil, errors.New("尚未连接数据库")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return sess.Tables(ctx, schema)
}

// TableDetail 读取列、索引与建表语句。
func (a *App) TableDetail(schema, table string) (*store.TableDetail, error) {
	a.mu.Lock()
	sess := a.sess
	a.mu.Unlock()
	if sess == nil {
		return nil, errors.New("尚未连接数据库")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return sess.Detail(ctx, schema, table)
}

// CheckSQL 只做只读校验，用于输入时的实时提示。
func (a *App) CheckSQL(sqlText string) guard.Report {
	return guard.Inspect(sqlText)
}

// CopyText 写系统剪贴板。走 Wails 运行时，不依赖浏览器的安全上下文限制。
func (a *App) CopyText(text string) error {
	if a.ctx == nil {
		return errors.New("运行时尚未就绪")
	}
	if text == "" {
		return errors.New("没有可复制的内容")
	}
	return runtime.ClipboardSetText(a.ctx, text)
}

// PickSQLiteFile 打开系统文件选择框，挑选本地 SQLite 数据库文件。
func (a *App) PickSQLiteFile() string {
	path, err := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "选择 SQLite 数据库文件",
		Filters: []runtime.FileFilter{
			{DisplayName: "SQLite 数据库 (*.db;*.sqlite;*.sqlite3;*.db3)", Pattern: "*.db;*.sqlite;*.sqlite3;*.db3"},
			{DisplayName: "所有文件", Pattern: "*.*"},
		},
	})
	if err != nil {
		return ""
	}
	return path
}

// ExplainResponse 把校验结论、计划和错误一起返回，
// 让界面能同时展示"为什么被拦下"和"计划长什么样"。
// Advice 是自动诊断结论：每次分析都附带，不需要用户额外点。
type ExplainResponse struct {
	Report guard.Report   `json:"report"`
	Result *plan.Result   `json:"result"`
	Advice *advise.Report `json:"advice"`
	Error  string         `json:"error"`
}

// Explain 校验并执行 EXPLAIN。
// analyze=true 时会真实执行查询以获取逐节点实际行数。
func (a *App) Explain(sqlText string, analyze bool) ExplainResponse {
	resp := ExplainResponse{Report: guard.Inspect(sqlText)}
	if !resp.Report.Allowed {
		resp.Error = resp.Report.Reason
		return resp
	}

	a.mu.Lock()
	sess := a.sess
	a.mu.Unlock()
	if sess == nil {
		resp.Error = "尚未连接数据库，请先建立连接"
		return resp
	}

	result, err := sess.Explain(context.Background(), strings.TrimSpace(sqlText), analyze)
	if err != nil {
		resp.Error = explainErrText(err)
		return resp
	}
	resp.Result = result
	report := advise.Analyze(result, strings.TrimSpace(sqlText))
	resp.Advice = &report
	return resp
}

func explainErrText(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") ||
		strings.Contains(msg, "canceling statement"):
		return "执行超时（超过 60 秒），请缩小查询范围或补充过滤条件"
	case strings.Contains(msg, "read only") || strings.Contains(msg, "READ ONLY"):
		return "数据库拒绝了写操作（只读会话已生效）：" + msg
	case strings.Contains(msg, "syntax") || strings.Contains(msg, "Syntax"):
		return "SQL 语法错误：" + msg
	}
	return fmt.Sprintf("EXPLAIN 执行失败：%s", msg)
}
