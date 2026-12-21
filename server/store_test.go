package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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
		{s.db, "journal_mode", "wal"}, {s.db, "user_version", "4"},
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
	if got, err := queryScrollback(ctx, s.db); err != nil || got != 23456 {
		t.Fatalf("scrollback = %d: %v", got, err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("clean shutdown left %s: %v", suffix, err)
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
	if names, err := s.loadNames(); err != nil || len(names) != 0 {
		t.Fatalf("imported old sessions: %v %v", names, err)
	}
	if _, err := os.Stat(sessions); err != nil {
		t.Fatal(err)
	}
	want := sessionOrder{Workspaces: []string{"/x", "/tmp", ""}, Sessions: map[string][]string{"": {"old", "other"}, "/tmp": {"past"}}}
	if got, err := s.loadOrder(); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("migrated order = %+v: %v", got, err)
	}
	if got, err := queryScrollback(t.Context(), s.db); err != nil || got != 0 {
		t.Fatalf("migrated scrollback = %d: %v", got, err)
	}
	if data, err := os.ReadFile(sessions + ".migrated"); err != nil || string(data) != "previous backup" {
		t.Fatalf("existing archive changed: %q %v", data, err)
	}
	for _, pattern := range []string{settings + ".migrated", order + ".migrated"} {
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
		if got, err := s.loadOrder(); err != nil || len(got.Workspaces) != 0 || len(got.Sessions) != 0 {
			t.Fatalf("partial order published: %v %v", got, err)
		}
		if got, err := queryScrollback(t.Context(), s.db); err != nil || got != defaultScrollback {
			t.Fatalf("invalid settings not reset: %d %v", got, err)
		}
		for file, want := range map[string]string{"sessions.json": reg, "settings.json.corrupt-*": settings, "order.json": order} {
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
			if name != "settings.json" {
				testStore(t, dir)
				return
			}
			path := filepath.Join(dir, dbFilename)
			if _, err := openStore(path); err == nil || !strings.Contains(err.Error(), source) {
				t.Fatalf("expected useful I/O error, got %v", err)
			}
		})
	}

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
		if _, err := openStore(s.path); err == nil || !strings.Contains(err.Error(), "核心存储表") {
			t.Fatalf("server ignored missing metadata table: %v", err)
		}
	})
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

func TestStoreUpgradeKeepsLegacyTables(t *testing.T) {
	for _, version := range []int{2, 3} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			dir := t.TempDir()
			db, err := sql.Open("sqlite", filepath.Join(dir, dbFilename))
			if err != nil {
				t.Fatal(err)
			}
			for _, migration := range schemaMigrations[:version] {
				if _, err := db.Exec(migration); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec(fmt.Sprintf(`CREATE TABLE sessions(id TEXT PRIMARY KEY,name TEXT);
 INSERT INTO sessions VALUES('t1','old');
 INSERT INTO store_meta VALUES('legacy_json_migrated','1');
 INSERT INTO settings VALUES('scrollback','123');
 INSERT INTO workspace_order VALUES(0,'/x');
 INSERT INTO session_order VALUES('/x',0,'t1');
 INSERT INTO open_workspaces VALUES('/x',5);
 PRAGMA user_version=%d`, version)); err != nil {
				t.Fatal(err)
			}
			if version == 3 {
				if _, err := db.Exec("INSERT INTO session_names VALUES('t1','custom','stamp')"); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			s := testStore(t, dir)
			var count int
			if err := s.db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='open_workspaces'").Scan(&count); err != nil || count != 0 {
				t.Fatal(count, err)
			}
			var name string
			if err := s.db.QueryRow("SELECT name FROM sessions WHERE id='t1'").Scan(&name); err != nil || name != "old" {
				t.Fatal(name, err)
			}
			names, err := s.loadNames()
			if err != nil || version == 3 && names["t1"] != "custom" || version == 2 && len(names) != 0 {
				t.Fatal(names, err)
			}
			if order, err := s.loadOrder(); err != nil || !reflect.DeepEqual(order, sessionOrder{[]string{"/x"}, map[string][]string{"/x": {"t1"}}}) {
				t.Fatal(order, err)
			}
			if lines, err := queryScrollback(t.Context(), s.db); err != nil || lines != 123 {
				t.Fatal(lines, err)
			}
			if ok, err := legacyMigrated(t.Context(), s.db); err != nil || !ok {
				t.Fatal(ok, err)
			}
		})
	}
}
