// Package store 负责数据库连接、只读会话加固、元数据读取与 EXPLAIN 执行。
//
// 安全模型（三层防御）：
//  1. internal/guard 在语句层面拒绝非 SELECT/WITH；
//  2. 本包在连接层面把会话设为只读（MySQL: SET SESSION TRANSACTION READ ONLY，
//     PostgreSQL: SET default_transaction_read_only = on，SQLite: mode=ro 打开文件）；
//  3. 发给数据库的永远是 "EXPLAIN " + 用户语句，而 EXPLAIN 本身不会执行语句。
//
// 连接池刻意限制为 1 条连接：只读设置是会话级的，多连接会绕过它。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"sql-plan-viewer/internal/plan"
)

// Config 是一次数据库连接的配置。
type Config struct {
	Driver   string `json:"driver"` // mysql | postgres | sqlite
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	Database string `json:"database"`
	File     string `json:"file"`
}

// Info 是连接建立后的摘要，用于界面顶部的状态栏。
type Info struct {
	Driver   string `json:"driver"`
	Version  string `json:"version"`
	Database string `json:"database"`
	Endpoint string `json:"endpoint"`
	ReadOnly bool   `json:"readOnly"`
	// Namespace 是"不写库名时解析到哪"：MySQL 的库名、PG 的首个 search_path 模式、SQLite 的 main。
	Namespace string `json:"namespace"`
	// AnalyzeMode 说明实测能做到哪一步：node（逐节点真实行数）
	// total（只有整条查询的真实返回行数）none（不支持实测）。
	AnalyzeMode string `json:"analyzeMode"`
	AnalyzeNote string `json:"analyzeNote"`
}

// Schema 是一个库 / 模式。
type Schema struct {
	Name   string `json:"name"`
	Tables int    `json:"tables"`
}

// Table 是一张表或视图。
type Table struct {
	Schema  string `json:"schema"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Rows    int64  `json:"rows"`
	Size    int64  `json:"size"`
	Comment string `json:"comment"`
}

// Column 是一列。
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
	Default  string `json:"default"`
	Key      string `json:"key"`
	Extra    string `json:"extra"`
	Comment  string `json:"comment"`
}

// Index 是一个索引。
type Index struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Unique  bool     `json:"unique"`
	Type    string   `json:"type"`
}

// TableDetail 是表详情。
type TableDetail struct {
	Table   Table    `json:"table"`
	Columns []Column `json:"columns"`
	Indexes []Index  `json:"indexes"`
	DDL     string   `json:"ddl"`
}

// Session 持有一条已加固为只读的连接。
type Session struct {
	cfg     Config
	db      *sql.DB
	driver  string
	version string
	// searchPath 只在 postgres 用：用户切了"默认模式"后记在这里，
	// 每条 SQL 发出前重新 SET 一次，避免连接被驱动重建后悄悄退回 public。
	searchPath string
}

// Open 建立连接并立即加固为只读。加固失败会直接报错关闭，
// 不允许在"不确定是否只读"的状态下继续使用。
func Open(cfg Config) (*Session, error) {
	driverName, dsn, err := buildDSN(cfg)
	if err != nil {
		return nil, err
	}

	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("打开连接失败: %w", err)
	}
	// 只读设置是会话级的，必须固定单连接
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, friendlyConnErr(cfg, err)
	}

	s := &Session{cfg: cfg, db: db, driver: cfg.Driver}
	if err := s.harden(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("只读会话加固失败，已中止连接: %w", err)
	}
	// 版本号决定 MySQL 能不能做逐节点实测，这里先取一次缓存住，
	// 取不到不致命（后续按"未知版本"处理，照样先试再降级）。
	_ = s.db.QueryRowContext(ctx, versionQuery(cfg.Driver)).Scan(&s.version)
	return s, nil
}

// versionQuery 返回读取服务器版本的语句。
func versionQuery(driver string) string {
	switch driver {
	case "mysql":
		return "SELECT VERSION()"
	case "postgres":
		return "SHOW server_version"
	case "sqlite":
		return "SELECT sqlite_version()"
	}
	return "SELECT 1"
}

func buildDSN(cfg Config) (string, string, error) {
	switch cfg.Driver {
	case "mysql":
		port := cfg.Port
		if port == 0 {
			port = 3306
		}
		mc := mysqldrv.NewConfig()
		mc.User = cfg.User
		mc.Passwd = cfg.Password
		mc.Net = "tcp"
		mc.Addr = net.JoinHostPort(cfg.Host, strconv.Itoa(port))
		mc.DBName = cfg.Database
		mc.ParseTime = false
		mc.Timeout = 8 * time.Second
		mc.ReadTimeout = 60 * time.Second
		mc.WriteTimeout = 60 * time.Second
		mc.MultiStatements = false
		mc.InterpolateParams = true
		mc.Params = map[string]string{"charset": "utf8mb4"}
		return "mysql", mc.FormatDSN(), nil

	case "postgres":
		port := cfg.Port
		if port == 0 {
			port = 5432
		}
		u := url.URL{
			Scheme: "postgres",
			User:   url.UserPassword(cfg.User, cfg.Password),
			Host:   net.JoinHostPort(cfg.Host, strconv.Itoa(port)),
			Path:   "/" + cfg.Database,
		}
		q := u.Query()
		q.Set("sslmode", "disable")
		q.Set("connect_timeout", "8")
		// 这里不能通过 URL 的 options 传 "-c default_transaction_read_only=on"：
		// url.Values.Encode 会把空格编码成 "+"，而 pgx 不会把它解码回空格，
		// PG 收到 "-c+default_transaction_read_only=on" 后会报
		// "unrecognized configuration parameter +default_transaction_read_only" 直接拒绝连接。
		// 只读由 harden() 的 SET default_transaction_read_only 保证，
		// 且 Open() 已固定 MaxOpenConns(1)，该会话级设置对唯一连接恒有效。
		u.RawQuery = q.Encode()
		return "pgx", u.String(), nil

	case "sqlite":
		if strings.TrimSpace(cfg.File) == "" {
			return "", "", errors.New("请选择 SQLite 数据库文件")
		}
		p := filepath.ToSlash(cfg.File)
		return "sqlite", "file:" + p + "?mode=ro&_pragma=busy_timeout(5000)", nil
	}
	return "", "", fmt.Errorf("不支持的数据库类型: %s", cfg.Driver)
}

// harden 把会话切换为只读并设置执行超时。
func (s *Session) harden(ctx context.Context) error {
	switch s.driver {
	case "mysql":
		if _, err := s.db.ExecContext(ctx, "SET SESSION TRANSACTION READ ONLY"); err != nil {
			return err
		}
		_, _ = s.db.ExecContext(ctx, "SET SESSION MAX_EXECUTION_TIME=60000")
	case "postgres":
		if _, err := s.db.ExecContext(ctx, "SET default_transaction_read_only = on"); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, "SET statement_timeout = '60s'"); err != nil {
			return err
		}
	case "sqlite":
		// 依靠 DSN 的 mode=ro，文件以只读方式打开
	}
	return nil
}

// Close 关闭连接。
func (s *Session) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB 暴露底层连接，仅用于自检与测试，业务代码请使用封装方法。
func (s *Session) DB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// Info 返回连接摘要。
func (s *Session) Info(ctx context.Context) (*Info, error) {
	info := &Info{Driver: s.driver, Database: s.cfg.Database, ReadOnly: true}

	var q string
	switch s.driver {
	case "mysql":
		q = "SELECT VERSION()"
		info.Endpoint = fmt.Sprintf("%s:%d/%s", s.cfg.Host, defaultPort(s.cfg.Port, 3306), s.cfg.Database)
	case "postgres":
		q = "SHOW server_version"
		info.Endpoint = fmt.Sprintf("%s:%d/%s", s.cfg.Host, defaultPort(s.cfg.Port, 5432), s.cfg.Database)
	case "sqlite":
		q = "SELECT sqlite_version()"
		info.Endpoint = s.cfg.File
		info.Database = filepath.Base(s.cfg.File)
		info.ReadOnly = true // mode=ro 打开，写入会被 SQLite 直接拒绝
	}

	var v string
	if err := s.db.QueryRowContext(ctx, q).Scan(&v); err != nil {
		info.Version = s.version
	} else {
		info.Version = v
		s.version = v
	}

	info.AnalyzeMode, info.AnalyzeNote = s.analyzeProfile()
	info.Namespace = s.Namespace()
	return info, nil
}

// analyzeProfile 告诉界面：这个连接在"实测"上能做到哪一步。
// 前端据此决定横幅文案，避免在 5.7 上承诺一个它给不出的能力。
func (s *Session) analyzeProfile() (string, string) {
	switch s.driver {
	case "postgres":
		return "node", "会用 EXPLAIN (ANALYZE) 把这条查询真实执行一次（只读会话仍锁死，写操作照样被拒）。查询本身慢的话，这里也会跟着等，超过 60 秒会中断。"
	case "sqlite":
		return "total", "SQLite 不提供逐节点实际行数。实测会真实执行一次并统计整条查询的返回行数（只读文件，写操作不可能生效）。超过 60 秒会中断。"
	case "mysql":
		if mysqlAnalyzeCapability(s.version) == capNodeLevel {
			return "node", "会用 EXPLAIN ANALYZE 把这条查询真实执行一次（只读会话仍锁死，写操作照样被拒）。查询本身慢的话，这里也会跟着等，超过 60 秒会中断。"
		}
		return "total", fmt.Sprintf(
			"当前 MySQL %s 不支持 EXPLAIN ANALYZE（该语法从 8.0.18 起才有），拿不到逐节点实际行数与耗时。"+
				"实测会真实执行一次查询，用 COUNT 包一层拿到整条语句的真实返回行数（只读会话仍锁死，写操作照样被拒）。超过 60 秒会中断。",
			s.version)
	}
	return "none", "这个数据库没有可用的实测方式，只能看估算计划。"
}

func defaultPort(p, def int) int {
	if p == 0 {
		return def
	}
	return p
}

// Schemas 列出所有库 / 模式。
func (s *Session) Schemas(ctx context.Context) ([]Schema, error) {
	out := []Schema{}
	switch s.driver {
	case "mysql":
		rows, err := s.db.QueryContext(ctx, `
			SELECT s.SCHEMA_NAME,
			       (SELECT COUNT(*) FROM information_schema.TABLES t WHERE t.TABLE_SCHEMA = s.SCHEMA_NAME)
			FROM information_schema.SCHEMATA s
			WHERE s.SCHEMA_NAME NOT IN ('information_schema','performance_schema','mysql','sys')
			ORDER BY s.SCHEMA_NAME`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var sc Schema
			if err := rows.Scan(&sc.Name, &sc.Tables); err != nil {
				return nil, err
			}
			out = append(out, sc)
		}
		return out, rows.Err()

	case "postgres":
		rows, err := s.db.QueryContext(ctx, `
			SELECT n.nspname,
			       (SELECT COUNT(*) FROM pg_class c
			        WHERE c.relnamespace = n.oid AND c.relkind IN ('r','p','v','m','f'))
			FROM pg_namespace n
			WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
			ORDER BY n.nspname`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var sc Schema
			if err := rows.Scan(&sc.Name, &sc.Tables); err != nil {
				return nil, err
			}
			out = append(out, sc)
		}
		return out, rows.Err()

	case "sqlite":
		var n int
		_ = s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%'`).Scan(&n)
		return append(out, Schema{Name: "main", Tables: n}), nil
	}
	return out, nil
}

// Tables 列出一个库 / 模式下的表与视图。
func (s *Session) Tables(ctx context.Context, schema string) ([]Table, error) {
	out := []Table{}
	switch s.driver {
	case "mysql":
		rows, err := s.db.QueryContext(ctx, `
			SELECT TABLE_NAME, TABLE_TYPE, IFNULL(TABLE_ROWS,0),
			       IFNULL(DATA_LENGTH,0) + IFNULL(INDEX_LENGTH,0), IFNULL(TABLE_COMMENT,'')
			FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = ?
			ORDER BY TABLE_NAME`, schema)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			t := Table{Schema: schema}
			var typ string
			if err := rows.Scan(&t.Name, &typ, &t.Rows, &t.Size, &t.Comment); err != nil {
				return nil, err
			}
			t.Type = strings.Replace(typ, "BASE TABLE", "TABLE", 1)
			out = append(out, t)
		}
		return out, rows.Err()

	case "postgres":
		rows, err := s.db.QueryContext(ctx, `
			SELECT c.relname,
			       CASE c.relkind
			         WHEN 'r' THEN 'TABLE'
			         WHEN 'p' THEN 'PARTITIONED'
			         WHEN 'v' THEN 'VIEW'
			         WHEN 'm' THEN 'MATVIEW'
			         WHEN 'f' THEN 'FOREIGN'
			         ELSE c.relkind::text END,
			       GREATEST(c.reltuples, 0)::bigint,
			       pg_total_relation_size(c.oid),
			       COALESCE(obj_description(c.oid, 'pg_class'), '')
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relkind IN ('r','p','v','m','f')
			ORDER BY c.relname`, schema)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			t := Table{Schema: schema}
			if err := rows.Scan(&t.Name, &t.Type, &t.Rows, &t.Size, &t.Comment); err != nil {
				return nil, err
			}
			out = append(out, t)
		}
		return out, rows.Err()

	case "sqlite":
		rows, err := s.db.QueryContext(ctx, `
			SELECT name, CASE type WHEN 'view' THEN 'VIEW' ELSE 'TABLE' END
			FROM sqlite_master
			WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%'
			ORDER BY name`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			t := Table{Schema: "main"}
			if err := rows.Scan(&t.Name, &t.Type); err != nil {
				return nil, err
			}
			out = append(out, t)
		}
		return out, rows.Err()
	}
	return out, nil
}

// Detail 读取一张表的列、索引与建表语句。
func (s *Session) Detail(ctx context.Context, schema, table string) (*TableDetail, error) {
	d := &TableDetail{Table: Table{Schema: schema, Name: table}}
	switch s.driver {
	case "mysql":
		if err := s.mysqlDetail(ctx, schema, table, d); err != nil {
			return nil, err
		}
	case "postgres":
		if err := s.postgresDetail(ctx, schema, table, d); err != nil {
			return nil, err
		}
	case "sqlite":
		if err := s.sqliteDetail(ctx, table, d); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (s *Session) mysqlDetail(ctx context.Context, schema, table string, d *TableDetail) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, IFNULL(COLUMN_DEFAULT,''),
		       IFNULL(COLUMN_KEY,''), IFNULL(EXTRA,''), IFNULL(COLUMN_COMMENT,'')
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY ORDINAL_POSITION`, schema, table)
	if err != nil {
		return err
	}
	for rows.Next() {
		var c Column
		var nullable string
		if err := rows.Scan(&c.Name, &c.Type, &nullable, &c.Default, &c.Key, &c.Extra, &c.Comment); err != nil {
			rows.Close()
			return err
		}
		c.Nullable = nullable == "YES"
		d.Columns = append(d.Columns, c)
	}
	rows.Close()

	idxRows, err := s.db.QueryContext(ctx, `
		SELECT INDEX_NAME, NON_UNIQUE, SEQ_IN_INDEX, COLUMN_NAME, INDEX_TYPE
		FROM information_schema.STATISTICS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY INDEX_NAME, SEQ_IN_INDEX`, schema, table)
	if err != nil {
		return err
	}
	defer idxRows.Close()

	byName := map[string]*Index{}
	order := []string{}
	for idxRows.Next() {
		var name, col, typ string
		var nonUnique int
		var seq int
		if err := idxRows.Scan(&name, &nonUnique, &seq, &col, &typ); err != nil {
			return err
		}
		ix, ok := byName[name]
		if !ok {
			ix = &Index{Name: name, Unique: nonUnique == 0, Type: typ}
			byName[name] = ix
			order = append(order, name)
		}
		ix.Columns = append(ix.Columns, col)
	}
	for _, n := range order {
		d.Indexes = append(d.Indexes, *byName[n])
	}

	if safeIdent(schema) && safeIdent(table) {
		d.DDL = s.showCreateDDL(ctx, schema, table)
	}
	return nil
}

// showCreateDDL 取 MySQL 的建表语句。
// 表返回 2 列（Table, Create Table），视图返回 4 列（View, Create View,
// character_set_client, collation_connection），所以这里按列名动态取值，
// 不能写死 Scan 目标个数——写死会让视图的建表语句永远是空。
func (s *Session) showCreateDDL(ctx context.Context, schema, table string) string {
	q := fmt.Sprintf("SHOW CREATE TABLE `%s`.`%s`", schema, table)
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		// 视图在部分版本上要用 SHOW CREATE VIEW
		q = fmt.Sprintf("SHOW CREATE VIEW `%s`.`%s`", schema, table)
		rows, err = s.db.QueryContext(ctx, q)
		if err != nil {
			return ""
		}
	}
	defer rows.Close()
	if !rows.Next() {
		return ""
	}

	cols, err := rows.Columns()
	if err != nil {
		return ""
	}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return ""
	}
	for i, name := range cols {
		if strings.HasPrefix(strings.ToLower(name), "create ") && vals[i].Valid {
			return vals[i].String
		}
	}
	// 列名不认识就退回第二列（MySQL 的固定约定）
	if len(vals) > 1 && vals[1].Valid {
		return vals[1].String
	}
	return ""
}

func (s *Session) postgresDetail(ctx context.Context, schema, table string, d *TableDetail) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.column_name, c.data_type, c.is_nullable, COALESCE(c.column_default,''),
		       COALESCE(col_description(pc.oid, c.ordinal_position::int), '')
		FROM information_schema.columns c
		JOIN pg_class pc ON pc.relname = c.table_name
		JOIN pg_namespace pn ON pn.oid = pc.relnamespace AND pn.nspname = c.table_schema
		WHERE c.table_schema = $1 AND c.table_name = $2
		ORDER BY c.ordinal_position`, schema, table)
	if err != nil {
		return err
	}
	for rows.Next() {
		var c Column
		var nullable string
		if err := rows.Scan(&c.Name, &c.Type, &nullable, &c.Default, &c.Comment); err != nil {
			rows.Close()
			return err
		}
		c.Nullable = nullable == "YES"
		d.Columns = append(d.Columns, c)
	}
	rows.Close()

	idxRows, err := s.db.QueryContext(ctx, `
		SELECT i.relname, ix.indisunique, a.attname
		FROM pg_class t
		JOIN pg_namespace n ON n.oid = t.relnamespace
		JOIN pg_index ix ON ix.indrelid = t.oid
		JOIN pg_class i ON i.oid = ix.indexrelid
		JOIN generate_subscripts(ix.indkey, 1) AS s(ord) ON true
		JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = ix.indkey[s.ord]
		WHERE n.nspname = $1 AND t.relname = $2
		ORDER BY i.relname, s.ord`, schema, table)
	if err != nil {
		return err
	}
	defer idxRows.Close()

	byName := map[string]*Index{}
	order := []string{}
	for idxRows.Next() {
		var name, col string
		var unique bool
		if err := idxRows.Scan(&name, &unique, &col); err != nil {
			return err
		}
		ix, ok := byName[name]
		if !ok {
			ix = &Index{Name: name, Unique: unique, Type: "btree"}
			byName[name] = ix
			order = append(order, name)
		}
		ix.Columns = append(ix.Columns, col)
	}
	for _, n := range order {
		d.Indexes = append(d.Indexes, *byName[n])
	}

	// 主键列回填到列信息里
	for _, ix := range d.Indexes {
		if strings.HasSuffix(ix.Name, "_pkey") {
			for i := range d.Columns {
				for _, c := range ix.Columns {
					if d.Columns[i].Name == c {
						d.Columns[i].Key = "PRI"
					}
				}
			}
		}
	}

	// 视图 / 物化视图不能拼成 CREATE TABLE，要按 pg_get_viewdef 还原
	var relkind, viewdef string
	_ = s.db.QueryRowContext(ctx, `
		SELECT c.relkind, COALESCE(pg_get_viewdef(c.oid, true), '')
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2`, schema, table).Scan(&relkind, &viewdef)

	switch relkind {
	case "v":
		d.Table.Type = "VIEW"
		d.DDL = fmt.Sprintf("CREATE VIEW %s.%s AS\n%s", schema, table, strings.TrimSpace(viewdef))
		if !strings.HasSuffix(d.DDL, ";") {
			d.DDL += ";"
		}
	case "m":
		d.Table.Type = "VIEW"
		d.DDL = fmt.Sprintf("CREATE MATERIALIZED VIEW %s.%s AS\n%s", schema, table, strings.TrimSpace(viewdef))
		if !strings.HasSuffix(d.DDL, ";") {
			d.DDL += ";"
		}
	default:
		d.Table.Type = "TABLE"
		d.DDL = buildPostgresDDL(schema, table, d.Columns, d.Indexes)
	}
	return nil
}

// buildPostgresDDL 用已读到的列与索引还原一份建表语句。
// PostgreSQL 没有 SHOW CREATE TABLE，只能按 information_schema 的结果拼。
func buildPostgresDDL(schema, table string, cols []Column, idxs []Index) string {
	if len(cols) == 0 {
		return ""
	}
	var lines []string
	for _, c := range cols {
		line := "    " + c.Name + " " + c.Type
		if !c.Nullable {
			line += " NOT NULL"
		}
		if def := strings.TrimSpace(c.Default); def != "" {
			line += " DEFAULT " + def
		}
		lines = append(lines, line)
	}

	var pk []string
	var idxLines []string
	for _, ix := range idxs {
		if strings.HasSuffix(ix.Name, "_pkey") {
			pk = append(pk, ix.Columns...)
			continue
		}
		kw := "CREATE INDEX"
		if ix.Unique {
			kw = "CREATE UNIQUE INDEX"
		}
		idxLines = append(idxLines, fmt.Sprintf("%s %s ON %s.%s (%s);",
			kw, ix.Name, schema, table, strings.Join(ix.Columns, ", ")))
	}
	if len(pk) > 0 {
		lines = append(lines, fmt.Sprintf("    CONSTRAINT %s_pkey PRIMARY KEY (%s)",
			table, strings.Join(pk, ", ")))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s.%s (\n", schema, table)
	b.WriteString(strings.Join(lines, ",\n"))
	b.WriteString("\n);\n")
	if len(idxLines) > 0 {
		b.WriteString("\n")
		b.WriteString(strings.Join(idxLines, "\n"))
		b.WriteString("\n")
	}
	return b.String()
}

func (s *Session) sqliteDetail(ctx context.Context, table string, d *TableDetail) error {
	q := fmt.Sprintf("PRAGMA table_info(%s)", quoteSQLite(table))
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		c := Column{Name: name, Type: typ, Nullable: notNull == 0, Default: dflt.String}
		if pk > 0 {
			c.Key = "PRI"
		}
		d.Columns = append(d.Columns, c)
	}
	rows.Close()

	q = fmt.Sprintf("PRAGMA index_list(%s)", quoteSQLite(table))
	rows, err = s.db.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	type rawIdx struct {
		name   string
		unique int
	}
	var raw []rawIdx
	for rows.Next() {
		var seq int
		var name string
		var unique int
		var origin, partial string
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			rows.Close()
			return err
		}
		_ = seq
		raw = append(raw, rawIdx{name: name, unique: unique})
	}
	rows.Close()

	for _, ri := range raw {
		ix := Index{Name: ri.name, Unique: ri.unique != 0, Type: "btree"}
		colRows, err := s.db.QueryContext(ctx, fmt.Sprintf("PRAGMA index_info(%s)", quoteSQLite(ri.name)))
		if err == nil {
			for colRows.Next() {
				var seqno, cid int
				var name string
				if err := colRows.Scan(&seqno, &cid, &name); err == nil {
					ix.Columns = append(ix.Columns, name)
				}
			}
			colRows.Close()
		}
		d.Indexes = append(d.Indexes, ix)
	}

	var ddl sql.NullString
	_ = s.db.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE name = ?", table).Scan(&ddl)
	d.DDL = ddl.String
	return nil
}

// Explain 执行 EXPLAIN 并把结果归一化为统一模型。
// 传入的 sqlText 必须已经通过 guard 校验。
//
// analyze=true 时改用 EXPLAIN ANALYZE —— 语句会被真实执行。
// 由于 guard 只放行 SELECT / WITH，且会话层已钉成只读，
// 这里最多只会"真的跑一遍查询"，不可能写库。代价是查询本身的耗时。
func (s *Session) Explain(ctx context.Context, sqlText string, analyze bool) (*plan.Result, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	// 用户切过默认模式的话，先把 search_path 钉回来再发 SQL
	if err := s.applySearchPath(ctx); err != nil {
		return nil, err
	}

	switch s.driver {
	case "mysql":
		if analyze {
			// 8.0.18+ 走 EXPLAIN ANALYZE（逐节点真实行数）；
			// 更早的版本（比如 5.7）退成估算计划 + 真实返回行数，见 mysqlcompat.go
			return s.mysqlAnalyzeCompat(ctx, sqlText, start)
		}
		return s.mysqlExplainEstimate(ctx, sqlText, start)

	case "postgres":
		explainSQL := "EXPLAIN (FORMAT JSON, COSTS TRUE, VERBOSE FALSE) " + sqlText
		if analyze {
			explainSQL = "EXPLAIN (ANALYZE, FORMAT JSON, COSTS TRUE, VERBOSE FALSE) " + sqlText
		}
		var raw string
		if err := s.db.QueryRowContext(ctx, explainSQL).Scan(&raw); err != nil {
			return nil, err
		}
		arr, err := decodeJSONArray(raw)
		if err != nil {
			return nil, err
		}
		res, err := plan.FromPostgres(arr)
		if err != nil {
			return nil, err
		}
		res.ExplainSQL = explainSQL
		res.Raw = raw
		res.ElapsedMs = time.Since(start).Milliseconds()
		return res, nil

	case "sqlite":
		explainSQL := "EXPLAIN QUERY PLAN " + sqlText
		rows, err := s.db.QueryContext(ctx, explainSQL)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		cols, _ := rows.Columns()
		var out []plan.SQLiteRow
		for rows.Next() {
			var id, parent int64
			var notused int64
			var detail string
			if len(cols) >= 4 {
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					return nil, err
				}
			} else {
				if err := rows.Scan(&id, &parent, &detail); err != nil {
					return nil, err
				}
			}
			out = append(out, plan.SQLiteRow{ID: id, Parent: parent, Detail: detail})
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		res := plan.FromSQLite(out)
		res.ExplainSQL = explainSQL
		res.Raw = sqliteRawString(out)
		res.ElapsedMs = time.Since(start).Milliseconds()

		if analyze {
			// SQLite 无法报告逐节点实际行数，退一步：真跑一遍，统计结果集大小。
			count, truncated, runErr := s.sqliteCountRows(ctx, sqlText)
			if runErr != nil {
				return nil, fmt.Errorf("实测执行失败: %w", runErr)
			}
			res.Analyzed = true
			res.ExecMs = float64(time.Since(start).Milliseconds())
			if res.Root != nil {
				res.Root.HasActual = true
				res.Root.ActualRows = float64(count)
				if truncated {
					res.Root.Rows = fmt.Sprintf("≥%d 行", count)
				} else {
					res.Root.Rows = fmt.Sprintf("%d 行", count)
				}
			}
			note := fmt.Sprintf("SQLite 不提供逐节点实际行数，这里只给出整条查询的真实返回行数：%d 行（耗时 %d ms）。", count, res.ElapsedMs)
			if truncated {
				note = fmt.Sprintf("SQLite 不提供逐节点实际行数，这里只给出整条查询的真实返回行数：已超过统计上限 %d 行（耗时 %d ms）。", count, res.ElapsedMs)
			}
			res.Notes = append(res.Notes, note)
		}
		return res, nil
	}
	return nil, fmt.Errorf("不支持的数据库类型: %s", s.driver)
}

// mysqlAnalyze 走 EXPLAIN ANALYZE：返回的是 TREE 文本，需要按行收集后解析。
func (s *Session) mysqlAnalyze(ctx context.Context, sqlText string, start time.Time) (*plan.Result, error) {
	explainSQL := "EXPLAIN ANALYZE " + sqlText
	rows, err := s.db.QueryContext(ctx, explainSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var b strings.Builder
	n := 0
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, err
		}
		if n > 0 {
			b.WriteString("\n")
		}
		b.WriteString(line)
		n++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	raw := b.String()

	res, err := plan.FromMySQLAnalyze(raw)
	if err != nil {
		return nil, err
	}
	res.ExplainSQL = explainSQL
	res.Raw = raw
	res.ElapsedMs = time.Since(start).Milliseconds()
	return res, nil
}

// sqliteCountRows 真实执行一次查询并统计结果行数，最多数到 5 万行就提前收手。
// 只用于 SQLite 的"实测"模式——它拿不到逐节点行数，至少把结果集大小告诉用户。
func (s *Session) sqliteCountRows(ctx context.Context, sqlText string) (int, bool, error) {
	const limit = 50000
	rows, err := s.db.QueryContext(ctx, sqlText)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return 0, false, err
	}
	holders := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range holders {
		ptrs[i] = &holders[i]
	}

	count := 0
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return count, false, err
		}
		count++
		if count >= limit {
			return limit, true, nil
		}
	}
	return count, false, rows.Err()
}

func sqliteRawString(rows []plan.SQLiteRow) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "id=%d parent=%d %s\n", r.ID, r.Parent, r.Detail)
	}
	return b.String()
}

func friendlyConnErr(cfg Config, err error) error {
	base := fmt.Sprintf("连接失败: %v", err)
	switch cfg.Driver {
	case "mysql":
		if strings.Contains(err.Error(), "Access denied") {
			return errors.New(base + "（用户名或密码错误，或该账号无权限访问此库）")
		}
		if strings.Contains(err.Error(), "connect") || strings.Contains(err.Error(), "timeout") {
			return errors.New(base + "（检查主机端口是否可达、防火墙是否放行）")
		}
	case "postgres":
		if strings.Contains(err.Error(), "password authentication failed") {
			return errors.New(base + "（用户名或密码错误）")
		}
	}
	return errors.New(base)
}

func safeIdent(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '$' || r == '-') {
			return false
		}
	}
	return true
}

func quoteSQLite(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
