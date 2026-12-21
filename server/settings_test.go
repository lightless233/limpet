package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func putScrollback(m *manager, body string) *httptest.ResponseRecorder {
	reply := httptest.NewRecorder()
	m.handler().ServeHTTP(reply, httptest.NewRequest("PUT", "/api/settings", strings.NewReader(body)))
	return reply
}

func requireScrollbackPut(t *testing.T, m *manager, value int) settingsResult {
	t.Helper()
	reply := putScrollback(m, fmt.Sprintf(`{"scrollback":%d}`, value))
	var result settingsResult
	if err := json.Unmarshal(reply.Body.Bytes(), &result); reply.Code != 200 || err != nil || result.Scrollback != value {
		t.Fatalf("PUT %d: status=%d body=%s err=%v", value, reply.Code, reply.Body, err)
	}
	return result
}

func TestScrollbackSettingsPersistence(t *testing.T) {
	m := testManager(t)
	get := func(want int) {
		t.Helper()
		resp := httptest.NewRecorder()
		m.handler().ServeHTTP(resp, httptest.NewRequest("GET", "/api/settings", nil))
		var body scrollbackSetting
		if err := json.Unmarshal(resp.Body.Bytes(), &body); resp.Code != 200 || err != nil || body.Scrollback != want {
			t.Fatalf("GET: status=%d body=%s want=%d", resp.Code, resp.Body, want)
		}
	}
	get(defaultScrollback)
	for _, invalid := range []string{
		`{}`, `null`, `{"scrollback":null}`, `{"scrollback":true}`, `{"scrollback":"10"}`,
		`{"scrollback":1.5}`, `{"scrollback":-1}`, `{"scrollback":1000001}`, `{"scrollback":2} []`, strings.Repeat(" ", 4097),
	} {
		if resp := putScrollback(m, invalid); resp.Code != 400 {
			t.Fatalf("invalid PUT %q returned %d", invalid[:min(len(invalid), 45)], resp.Code)
		}
	}
	get(defaultScrollback)
	var keyCount int
	if err := m.store.db.QueryRow("SELECT count(*) FROM settings WHERE key='scrollback'").Scan(&keyCount); err != nil || keyCount != 0 {
		t.Fatalf("invalid PUT or GET stored scrollback: %d %v", keyCount, err)
	}

	if got := requireScrollbackPut(t, m, maxScrollback); got.Applied != 0 || got.Unsupported != 0 || got.Failed != 0 {
		t.Fatal(got)
	}
	requireScrollbackPut(t, m, 0)
	info, err := os.Stat(m.store.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("database permissions: %v %v", info, err)
	}
	if err := m.close(); err != nil {
		t.Fatal(err)
	}
	m.store = testStore(t, filepath.Dir(m.store.path))
	if lines, err := queryScrollback(t.Context(), m.store.db); err != nil || lines != 0 {
		t.Fatalf("restart lost explicit zero: %d %v", lines, err)
	}

	if _, err := m.store.db.Exec(`CREATE TRIGGER fail_settings BEFORE INSERT ON settings
		BEGIN SELECT RAISE(ABORT, 'fixture settings failure'); END`); err != nil {
		t.Fatal(err)
	}
	if resp := putScrollback(m, `{"scrollback":2}`); resp.Code != 500 {
		t.Fatalf("write failure returned %d: %s", resp.Code, resp.Body)
	}
	get(0)
	if lines, err := queryScrollback(t.Context(), m.store.db); err != nil || lines != 0 {
		t.Fatalf("failed write changed disk: %d %v", lines, err)
	}

	for _, invalid := range []string{`{}`, `{"scrollback":null}`, `{"scrollback":1.5}`, `{"scrollback":-1}`, `{"scrollback":1000001}`, `{"scrollback":0}x`} {
		dir := t.TempDir()
		path := filepath.Join(dir, "settings.json")
		writeStoreFixture(t, path, invalid)
		restarted := testStore(t, dir)
		if got, err := queryScrollback(t.Context(), restarted.db); err != nil || got != defaultScrollback {
			t.Fatalf("server did not recover default: %d %v", got, err)
		}
		backups, err := filepath.Glob(path + ".corrupt-*")
		if err != nil || len(backups) != 1 {
			t.Fatalf("corrupt backups = %v, %v", backups, err)
		}
		if data, err := os.ReadFile(backups[0]); err != nil || string(data) != invalid {
			t.Fatalf("corrupt backup = %q, %v", data, err)
		}
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "settings.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(filepath.Join(dir, dbFilename)); err == nil {
		t.Fatal("server ignored a settings I/O error")
	}

}
