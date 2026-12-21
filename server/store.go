package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

const (
	dbFilename         = "limpet.db"
	legacyMigrationKey = "legacy_json_migrated"
)

var schemaMigrations = [...]string{`
CREATE TABLE settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE workspace_order (
  position INTEGER PRIMARY KEY,
  workspace_key TEXT NOT NULL UNIQUE
);
CREATE TABLE session_order (
  workspace_key TEXT NOT NULL,
  position INTEGER NOT NULL,
  session_id TEXT NOT NULL,
  PRIMARY KEY (workspace_key, position),
  UNIQUE (workspace_key, session_id)
);
CREATE TABLE store_meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);`, `
CREATE TABLE open_workspaces (
  workspace_key TEXT PRIMARY KEY,
  updated_at INTEGER NOT NULL
);`, `
CREATE TABLE session_names (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  updated_at TEXT NOT NULL
);`}

const currentSchemaVersion = len(schemaMigrations)

type store struct {
	path string
	db   *sql.DB
}

func sqliteDSN(path string, pragmas ...string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	query := url.Values{"mode": {"rw"}, "_pragma": pragmas}
	return (&url.URL{Scheme: "file", Path: abs, RawQuery: query.Encode()}).String(), nil
}

func openStore(path string) (_ *store, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("初始化 SQLite %s: %w", path, err)
		}
	}()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err == nil {
		if err = file.Close(); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if info, err := os.Stat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("数据库路径须为普通文件（当前 %v）", info.Mode())
	} else if info.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("修正数据库权限为 0600: %w", err)
		}
	}
	dsn, err := sqliteDSN(path, "busy_timeout(5000)", "foreign_keys(ON)", "synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	defer func() {
		if err != nil {
			err = errors.Join(err, db.Close())
		}
	}()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()

	var version int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return nil, fmt.Errorf("读取 schema 版本: %w", err)
	}
	if version < 0 || version > currentSchemaVersion {
		return nil, fmt.Errorf("不支持的 schema 版本 %d（当前 %d）", version, currentSchemaVersion)
	}
	var check string
	if err := conn.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&check); err != nil {
		return nil, fmt.Errorf("检查数据库: %w", err)
	}
	if check != "ok" {
		return nil, fmt.Errorf("数据库完整性检查失败: %s", check)
	}
	var journal string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		return nil, fmt.Errorf("开启 WAL: %w", err)
	}
	if journal != "wal" {
		return nil, fmt.Errorf("无法开启 WAL（journal_mode=%q）", journal)
	}
	for version < currentSchemaVersion {
		if err := migrateSchema(ctx, conn, version); err != nil {
			return nil, fmt.Errorf("迁移 schema %d → %d: %w", version, version+1, err)
		}
		version++
	}
	var tables int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN
		('session_names','settings','workspace_order','session_order','store_meta','open_workspaces')`).Scan(&tables); err != nil {
		return nil, fmt.Errorf("检查存储表: %w", err)
	}
	if tables != 6 {
		return nil, errors.New("数据库缺少核心存储表")
	}
	if err := migrateLegacy(ctx, conn, filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("迁移旧 JSON: %w", err)
	}
	return &store{path: path, db: db}, nil
}

func migrateSchema(ctx context.Context, conn *sql.Conn, version int) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schemaMigrations[version]); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(version+1)); err != nil {
		return err
	}
	return tx.Commit()
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func legacyMigrated(ctx context.Context, q rowQuerier) (bool, error) {
	var marker string
	err := q.QueryRowContext(ctx, "SELECT value FROM store_meta WHERE key = ?", legacyMigrationKey).Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil && marker != "1" {
		return false, fmt.Errorf("无效的 %s 标记 %q", legacyMigrationKey, marker)
	}
	return marker == "1", err
}

func migrateLegacy(ctx context.Context, conn *sql.Conn, dir string) error {
	migrated, err := legacyMigrated(ctx, conn)
	if err != nil || migrated {
		return err
	}

	var scrollback int
	var haveScrollback bool
	var order sessionOrder
	type legacyFile struct {
		path     string
		parse    func([]byte) error
		corrupt  bool
		imported bool
	}
	files := []legacyFile{
		{path: filepath.Join(dir, "settings.json"), parse: func(data []byte) error {
			var err error
			scrollback, err = parseScrollback(data)
			haveScrollback = err == nil
			return err
		}},
		{path: filepath.Join(dir, "order.json"), parse: func(data []byte) error {
			var parsed sessionOrder
			if err := json.Unmarshal(data, &parsed); err != nil {
				return err
			}
			order = normalizeSessionOrder(parsed)
			return nil
		}},
	}
	for i := range files {
		file := &files[i]
		isOrder := filepath.Base(file.path) == "order.json"
		data, err := os.ReadFile(file.path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			if !isOrder {
				return fmt.Errorf("读取 %s: %w", file.path, err)
			}
			log.Printf("读取旧排序 %s 失败，使用空排序: %v", file.path, err)
		default:
			if err := file.parse(data); err != nil {
				log.Printf("解析 %s 失败: %v", file.path, err)
				file.corrupt = !isOrder
			} else {
				file.imported = true
			}
		}
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA synchronous=FULL"); err != nil {
		return fmt.Errorf("设置迁移同步级别: %w", err)
	}
	if err := importLegacy(ctx, conn, haveScrollback, scrollback, order); err != nil {
		return err
	}
	var busy, logPages, checkpointed int
	checkpointErr := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &checkpointed)
	if _, err := conn.ExecContext(ctx, "PRAGMA synchronous=NORMAL"); err != nil {
		return fmt.Errorf("恢复常规同步级别: %w", err)
	}
	checkpointOK := checkpointErr == nil && busy == 0 && logPages == 0 && checkpointed == 0
	if !checkpointOK {
		if checkpointErr == nil {
			checkpointErr = fmt.Errorf("checkpoint busy=%d log=%d checkpointed=%d", busy, logPages, checkpointed)
		}
		log.Printf("旧 JSON 已提交，跳过本次迁移归档: %v", checkpointErr)
	}
	for _, file := range files {
		switch {
		case file.corrupt:
			target := fmt.Sprintf("%s.corrupt-%d", file.path, time.Now().UnixNano())
			if err := unix.Renameat2(unix.AT_FDCWD, file.path, unix.AT_FDCWD, target, unix.RENAME_NOREPLACE); err != nil {
				return fmt.Errorf("备份损坏文件 %s 到 %s: %w", file.path, target, err)
			}
			log.Printf("已备份损坏文件至 %s", target)
		case file.imported && checkpointOK:
			target := file.path + ".migrated"
			err := unix.Renameat2(unix.AT_FDCWD, file.path, unix.AT_FDCWD, target, unix.RENAME_NOREPLACE)
			if errors.Is(err, os.ErrExist) {
				target = fmt.Sprintf("%s-%d", target, time.Now().UnixNano())
				err = unix.Renameat2(unix.AT_FDCWD, file.path, unix.AT_FDCWD, target, unix.RENAME_NOREPLACE)
			}
			if err != nil {
				log.Printf("归档旧文件 %s 到 %s 失败: %v", file.path, target, err)
			}
		}
	}
	return nil
}

func importLegacy(ctx context.Context, conn *sql.Conn, haveScrollback bool, lines int, order sessionOrder) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if haveScrollback {
		if err := writeScrollback(tx, lines); err != nil {
			return fmt.Errorf("导入 settings.json: %w", err)
		}
	}
	if err := replaceOrder(tx, order); err != nil {
		return fmt.Errorf("导入 order.json: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO store_meta(key,value) VALUES (?, '1')", legacyMigrationKey); err != nil {
		return fmt.Errorf("记录旧 JSON 迁移标记: %w", err)
	}
	return tx.Commit()
}

type sqlExecer interface {
	Exec(string, ...any) (sql.Result, error)
}

func timeNanos(t time.Time) (sql.NullInt64, error) {
	if t.Before(time.Unix(0, math.MinInt64)) || t.After(time.Unix(0, math.MaxInt64)) {
		return sql.NullInt64{}, fmt.Errorf("时间 %s 超出 int64 纳秒范围", t.Format(time.RFC3339Nano))
	}
	return sql.NullInt64{Int64: t.UnixNano(), Valid: true}, nil
}

func writeScrollback(exec sqlExecer, lines int) error {
	_, err := exec.Exec(`INSERT INTO settings(key,value) VALUES ('scrollback',?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, strconv.Itoa(lines))
	return err
}

func replaceOrder(tx *sql.Tx, order sessionOrder) error {
	if _, err := tx.Exec("DELETE FROM workspace_order; DELETE FROM session_order"); err != nil {
		return err
	}
	for position, key := range order.Workspaces {
		if _, err := tx.Exec("INSERT INTO workspace_order(position,workspace_key) VALUES (?,?)", position, key); err != nil {
			return err
		}
	}
	for key, ids := range order.Sessions {
		for position, id := range ids {
			if _, err := tx.Exec("INSERT INTO session_order(workspace_key,position,session_id) VALUES (?,?,?)", key, position, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *store) saveOrder(order sessionOrder) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceOrder(tx, order); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) loadNames() (map[string]string, error) {
	rows, err := s.db.Query("SELECT id,name FROM session_names")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string]string)
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}

func queryScrollback(ctx context.Context, q rowQuerier) (int, error) {
	var value string
	err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='scrollback'").Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultScrollback, nil
	}
	if err != nil {
		return 0, err
	}
	lines, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("无效的 scrollback 值: %w", err)
	}
	if !validScrollback(&lines) {
		return 0, fmt.Errorf("scrollback 值 %d 超出允许范围", lines)
	}
	return lines, nil
}

func (s *store) loadOrder() (sessionOrder, error) {
	order := normalizeSessionOrder(sessionOrder{})
	workspaces, err := s.db.Query("SELECT workspace_key FROM workspace_order ORDER BY position")
	if err != nil {
		return order, err
	}
	for workspaces.Next() {
		var key string
		if err := workspaces.Scan(&key); err != nil {
			workspaces.Close()
			return order, err
		}
		order.Workspaces = append(order.Workspaces, key)
	}
	if err := workspaces.Err(); err != nil {
		return order, err
	}
	sessions, err := s.db.Query("SELECT workspace_key,session_id FROM session_order ORDER BY workspace_key,position")
	if err != nil {
		return order, err
	}
	defer sessions.Close()
	for sessions.Next() {
		var key, id string
		if err := sessions.Scan(&key, &id); err != nil {
			return order, err
		}
		order.Sessions[key] = append(order.Sessions[key], id)
	}
	return order, sessions.Err()
}

func (s *store) loadOpenWorkspaces() (map[string]time.Time, error) {
	rows, err := s.db.Query("SELECT workspace_key,updated_at FROM open_workspaces")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	workspaces := make(map[string]time.Time)
	for rows.Next() {
		var key string
		var updated int64
		if err := rows.Scan(&key, &updated); err != nil {
			return nil, err
		}
		workspaces[key] = time.Unix(0, updated).UTC()
	}
	return workspaces, rows.Err()
}

func (s *store) saveSession(id, name, key string, updated time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if name != "" {
		if _, err = tx.Exec("INSERT INTO session_names(id,name,updated_at) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,updated_at=excluded.updated_at", id, name, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if !updated.IsZero() {
		nanos, err := timeNanos(updated)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO open_workspaces(workspace_key,updated_at) VALUES (?,?)
			ON CONFLICT(workspace_key) DO UPDATE SET updated_at=max(updated_at,excluded.updated_at)`, key, nanos); err != nil {
			return fmt.Errorf("登记工作区 %q: %w", key, err)
		}
	}
	return tx.Commit()
}

func (s *store) removeWorkspace(key string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if key != tempWorkspaceKey {
		if _, err := tx.Exec("DELETE FROM open_workspaces WHERE workspace_key=?", key); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM workspace_order WHERE workspace_key=?", key); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("DELETE FROM session_order WHERE workspace_key=?", key); err != nil {
		return err
	}
	return tx.Commit()
}
