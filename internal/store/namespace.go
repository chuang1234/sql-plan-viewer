package store

// 指定默认库 / 模式。
//
// 同构库常常一堆：oms_ord / oms_prod / oms_inv、dev / test / prod……连在其中一个库里，
// 想跑别的库的表就得在 SQL 里到处写 `oms_ord`.`om_order`，写错一个字母就 1146。
// 这里给界面一个切换入口，语义是"不写库名时解析到哪"：
//
//	MySQL   → 换库名（重连到目标库，DSN 带库名最可靠，也不会被连接重建悄悄冲掉）
//	PG      → 库名换不了，只能换 search_path（模式）；切完每条 SQL 前重设一次
//	SQLite  → 只有一个 main，不支持
//
// 只读约束不受影响：切库只是选"在哪解析表名"，不产生任何写操作。

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrNamespaceUnsupported 表示当前驱动不支持指定库/模式。
var ErrNamespaceUnsupported = errors.New("当前数据库不支持切换默认库")

// Config 返回会话的连接参数（切库时用来重建连接）。
func (s *Session) Config() Config { return s.cfg }

// Driver 返回驱动名。
func (s *Session) Driver() string { return s.driver }

// Namespace 返回"不写库名时解析到哪"：MySQL 是库名，PG 是首个 search_path 模式，SQLite 是 main。
func (s *Session) Namespace() string {
	if s == nil {
		return ""
	}
	switch s.driver {
	case "mysql":
		return s.cfg.Database
	case "postgres":
		if s.searchPath != "" {
			return s.searchPath
		}
		return "public"
	case "sqlite":
		return "main"
	}
	return ""
}

// UseSearchPath 只给 PG 用：把默认模式切成 name（等价于 SET search_path TO "name"）。
// MySQL 换库走 WithDatabase + 重连，不走这里。
func (s *Session) UseSearchPath(ctx context.Context, name string) error {
	if s == nil || s.driver != "postgres" {
		return ErrNamespaceUnsupported
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("模式名不能为空")
	}
	if strings.ContainsAny(name, "\"`'\\;") {
		return fmt.Errorf("模式名里含非法字符：%q", name)
	}
	if _, err := s.db.ExecContext(ctx, `SET search_path TO "`+name+`"`); err != nil {
		return fmt.Errorf("切换到模式 %s 失败: %w", name, err)
	}
	s.searchPath = name
	return nil
}

// applySearchPath 在每条 SQL 前把 search_path 再钉一次。
// 单连接池虽然基本不会换连接，但驱动在遇到坏连接时会重建，
// 那时 search_path 会退回默认值——重设一次成本是零点几毫秒，比"切库静默失效"划算。
func (s *Session) applySearchPath(ctx context.Context) error {
	if s == nil || s.searchPath == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `SET search_path TO "`+s.searchPath+`"`)
	return err
}

// WithDatabase 返回"连到另一个库"的连接参数（只改了 Database 字段）。
func (c Config) WithDatabase(name string) Config {
	c.Database = name
	return c
}
