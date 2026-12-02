package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T, dir string) *store {
	t.Helper()
	s, err := openStore(filepath.Join(dir, dbFilename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.db.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func writeStoreFixture(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStoreOpenAndReaders(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "unicode 中 ? # %")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, dbFilename)
	dsn, err := sqliteDSN(path, "query_only(ON)", "busy_timeout(500)")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := reader.Ping(); err == nil {
		t.Fatal("mode=rw opened a missing file")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reader created database: %v", err)
	}

	s := testStore(t, dir)
	if err := writeScrollback(s.db, 23456); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has permissions %o", file, info.Mode().Perm())
		}
	}
	for _, check := range []struct {
		db           *sql.DB
		pragma, want string
	}{
		{s.db, "journal_mode", "wal"}, {s.db, "user_version", "2"},
		{s.db, "synchronous", "1"}, {s.db, "foreign_keys", "1"}, {s.db, "busy_timeout", "5000"},
		{reader, "query_only", "1"}, {reader, "busy_timeout", "500"},
	} {
		var got string
		if err := check.db.QueryRow("PRAGMA " + check.pragma).Scan(&got); err != nil || got != check.want {
			t.Errorf("%s = %q, want %q: %v", check.pragma, got, check.want, err)
		}
	}
	if err := writeScrollback(reader, 99); err == nil {
		t.Fatal("query_only did not reject a write")
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	read := func(ctx context.Context, tx *sql.Tx) (int, error) { return queryScrollback(ctx, tx) }
	legacy := func() (int, error) { t.Error("read legacy despite migrated DB"); return 0, nil }
	for _, running := range []bool{true, false} {
		if !running {
			if err := s.db.Close(); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"-wal", "-shm"} {
				if _, err := os.Stat(path + suffix); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("clean shutdown left %s: %v", suffix, err)
				}
			}
		}
		if got, err := readStoreValue(ctx, path, 500*time.Millisecond, read, legacy); err != nil || got != 23456 {
			t.Fatalf("running=%t: scrollback = %d: %v", running, got, err)
		}
	}

	// 模拟人工 cp 恢复的 0644 数据库文件：应自动收紧为 0600 并正常打开。
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	reopened := testStore(t, dir)
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("reopened database permissions = %v, %v; want 0600", info, err)
	}
	if got, err := queryScrollback(ctx, reopened.db); err != nil || got != 23456 {
		t.Fatalf("reopened scrollback = %d: %v", got, err)
	}
}

func TestStoreMigration(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions.json")
	settings := filepath.Join(dir, "settings.json")
	order := filepath.Join(dir, "order.json")
	writeStoreFixture(t, sessions, `{"old":{"name":"untimed"},"past":{"name":"old","createdAt":"2026-01-02T00:00:00.123456789Z","endedAt":"2026-01-03T00:00:00Z","cwd":"/x","cmd":"sh"}}`)
	writeStoreFixture(t, settings, `{"scrollback":0}`)
	writeStoreFixture(t, order, `{"workspaces":["/x","/tmp","/x",""],"sessions":{"":["old","","old","other"],"/tmp":["past"]}}`)
	writeStoreFixture(t, sessions+".migrated", "previous backup")
	s := testStore(t, dir)
	reg, err := queryRegistry(t.Context(), s.db)
	if err != nil || len(reg) != 2 || reg["old"].Name != "untimed" || !reg["old"].CreatedAt.IsZero() ||
		reg["past"].CreatedAt.Nanosecond() != 123456789 || reg["past"].Cwd != "/x" || reg["past"].Cmd != "sh" ||
		reg["past"].EndedAt == nil || reg["past"].EndedAt.UTC().Day() != 3 {
		t.Fatalf("migrated registry = %+v: %v", reg, err)
	}
	want := sessionOrder{Workspaces: []string{"/x", ""}, Sessions: map[string][]string{"": {"old", "other"}, "/tmp": {"past"}}}
	if got, err := s.loadOrder(); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("migrated order = %+v: %v", got, err)
	}
	if got, err := queryScrollback(t.Context(), s.db); err != nil || got != 0 {
		t.Fatalf("migrated scrollback = %d: %v", got, err)
	}
	if data, err := os.ReadFile(sessions + ".migrated"); err != nil || string(data) != "previous backup" {
		t.Fatalf("existing archive changed: %q %v", data, err)
	}
	for _, pattern := range []string{sessions + ".migrated-*", settings + ".migrated", order + ".migrated"} {
		if matches, err := filepath.Glob(pattern); err != nil || len(matches) != 1 {
			t.Fatalf("archive %s = %v: %v", pattern, matches, err)
		}
	}
	if err := writeScrollback(s.db, 123); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	// A first start interrupted before archiving leaves the old file in place.
	if err := os.Rename(settings+".migrated", settings); err != nil {
		t.Fatal(err)
	}
	reopened := testStore(t, dir)
	if got, err := queryScrollback(t.Context(), reopened.db); err != nil || got != 123 {
		t.Fatalf("restart replayed legacy value: %d %v", got, err)
	}
	if data, err := os.ReadFile(settings); err != nil || string(data) != `{"scrollback":0}` {
		t.Fatalf("restart touched the old file: %s %v", data, err)
	}
}

func TestStoreMigrationFailures(t *testing.T) {
	t.Run("partial parse and invalid settings", func(t *testing.T) {
		dir := t.TempDir()
		reg := `{"good":{"name":"discard"},"bad":{"name":2}}`
		settings := `{"scrollback":1000001}`
		order := `{"workspaces":["/a"],"sessions":{"x":1}}`
		for file, data := range map[string]string{"sessions.json": reg, "settings.json": settings, "order.json": order} {
			writeStoreFixture(t, filepath.Join(dir, file), data)
		}
		s := testStore(t, dir)
		if got, err := queryRegistry(t.Context(), s.db); err != nil || len(got) != 0 {
			t.Fatalf("partial registry published: %v %v", got, err)
		}
		if got, err := s.loadOrder(); err != nil || len(got.Workspaces) != 0 || len(got.Sessions) != 0 {
			t.Fatalf("partial order published: %v %v", got, err)
		}
		if got, err := queryScrollback(t.Context(), s.db); err != nil || got != defaultScrollback {
			t.Fatalf("invalid settings not reset: %d %v", got, err)
		}
		for file, want := range map[string]string{"sessions.json.corrupt-*": reg, "settings.json.corrupt-*": settings, "order.json": order} {
			matches, err := filepath.Glob(filepath.Join(dir, file))
			if err != nil || len(matches) != 1 {
				t.Fatalf("preserved %s: %v %v", file, matches, err)
			}
			if got, err := os.ReadFile(matches[0]); err != nil || string(got) != want {
				t.Fatalf("preserved %s contents = %s: %v", file, got, err)
			}
		}
	})

	for _, name := range []string{"sessions.json", "settings.json", "order.json"} {
		t.Run(name+" directory", func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, name)
			if err := os.Mkdir(source, 0o700); err != nil {
				t.Fatal(err)
			}
			if name == "order.json" {
				testStore(t, dir)
				return
			}
			path := filepath.Join(dir, dbFilename)
			if _, err := openStore(path); err == nil || !strings.Contains(err.Error(), source) {
				t.Fatalf("expected useful I/O error, got %v", err)
			}
		})
	}

	t.Run("time conversion rolls back and preserves all files", func(t *testing.T) {
		dir := t.TempDir()
		reg := filepath.Join(dir, "sessions.json")
		settings := filepath.Join(dir, "settings.json")
		writeStoreFixture(t, reg, `{"old":{"createdAt":"1600-01-01T00:00:00Z"}}`)
		writeStoreFixture(t, settings, `{"scrollback":321}`)
		if _, err := openStore(filepath.Join(dir, dbFilename)); err == nil || !strings.Contains(err.Error(), "int64") {
			t.Fatalf("invalid time: %v", err)
		}
		for _, path := range []string{reg, settings} {
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}
		}
		writeStoreFixture(t, reg, `{"old":{"createdAt":"1969-12-31T23:59:59.999999999Z"}}`)
		s := testStore(t, dir)
		if got, err := queryScrollback(t.Context(), s.db); err != nil || got != 321 {
			t.Fatalf("retry failed to import: %d %v", got, err)
		}
	})
}

func TestStoreRejectsBadOrFutureSchema(t *testing.T) {
	t.Run("corrupt", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), dbFilename)
		writeStoreFixture(t, path, "not sqlite")
		if _, err := openStore(path); err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("open corrupt database: %v", err)
		}
	})
	t.Run("future", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), dbFilename)
		writeStoreFixture(t, path, "")
		dsn, err := sqliteDSN(path)
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec("PRAGMA user_version=99"); err != nil {
			t.Fatal(err)
		}
		if _, err := openStore(path); err == nil || !strings.Contains(err.Error(), "99") {
			t.Fatalf("open future version: %v", err)
		}
		var mode string
		if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "delete" {
			t.Fatalf("future database journal mode changed to %q: %v", mode, err)
		}
	})
	t.Run("versioned missing table", func(t *testing.T) {
		s := testStore(t, t.TempDir())
		if _, err := s.db.Exec("DROP TABLE store_meta"); err != nil {
			t.Fatal(err)
		}
		read := func(ctx context.Context, tx *sql.Tx) (int, error) { return queryScrollback(ctx, tx) }
		legacy := func() (int, error) { t.Error("fell back from broken versioned database"); return 0, nil }
		if _, err := readStoreValue(t.Context(), s.path, 500*time.Millisecond, read, legacy); err == nil {
			t.Fatal("reader ignored missing metadata table")
		}
		if _, err := openStore(s.path); err == nil || !strings.Contains(err.Error(), "核心存储表") {
			t.Fatalf("server ignored missing metadata table: %v", err)
		}
	})
}

func TestStoreFallbackRechecksAllResults(t *testing.T) {
	for _, fallbackErr := range []error{nil, os.ErrNotExist, errors.New("read failed")} {
		t.Run("fallback error="+fmt.Sprint(fallbackErr), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, dbFilename)
			writeStoreFixture(t, path, "") // server created file but has not set up schema
			read := func(ctx context.Context, tx *sql.Tx) (int, error) { return queryScrollback(ctx, tx) }
			settings := filepath.Join(dir, "settings.json")
			writeStoreFixture(t, settings, `{"scrollback":200}`)
			fallback := func() (int, error) {
				testStore(t, dir)
				return 0, fallbackErr
			}
			if got, err := readStoreValue(t.Context(), path, 500*time.Millisecond, read, fallback); err != nil || got != 200 {
				t.Fatalf("fallback was not replaced by migrated value: %d %v", got, err)
			}
		})
	}
}

func TestStoreReaderBusyBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), dbFilename)
	writeStoreFixture(t, path, "")
	dsn, err := sqliteDSN(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	defer db.Exec("ROLLBACK")
	ctx, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
	defer cancel()
	begin := time.Now()
	read := func(ctx context.Context, tx *sql.Tx) (int, error) { return queryScrollback(ctx, tx) }
	legacy := func() (int, error) { t.Error("database lock was treated as missing"); return 0, nil }
	if _, err := readStoreValue(ctx, path, 500*time.Millisecond, read, legacy); err == nil {
		t.Fatal("reader unexpectedly succeeded with exclusive lock")
	}
	if elapsed := time.Since(begin); elapsed >= frameBudget {
		t.Fatalf("blocked reader exceeded worker frame budget: %v", elapsed)
	}
}

func TestStoreBusyCheckpointPreservesOriginal(t *testing.T) {
	dir := t.TempDir()
	s := testStore(t, dir)
	if _, err := s.db.Exec("DELETE FROM store_meta"); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(dir, "settings.json")
	const legacy = `{"scrollback":1234}`
	writeStoreFixture(t, settings, legacy)
	dsn, err := sqliteDSN(s.path, "query_only(ON)")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if migrated, err := legacyMigrated(t.Context(), tx); err != nil || migrated {
		t.Fatalf("reader did not establish a pre-migration snapshot: %t %v", migrated, err)
	}
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), "PRAGMA busy_timeout=20"); err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacy(t.Context(), conn, dir); err != nil {
		t.Fatal(err)
	}
	if got, err := queryScrollback(t.Context(), conn); err != nil || got != 1234 {
		t.Fatalf("failed to commit migration: %d %v", got, err)
	}
	if contents, err := os.ReadFile(settings); err != nil || string(contents) != legacy {
		t.Fatalf("busy checkpoint moved the original: %q %v", contents, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacy(t.Context(), conn, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(settings); err != nil {
		t.Fatalf("restart touched the original: %v", err)
	}
}
