package main

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func orderRequest(m *manager, method, body string) *httptest.ResponseRecorder {
	reply := httptest.NewRecorder()
	m.handler().ServeHTTP(reply, httptest.NewRequest(method, "/api/order", strings.NewReader(body)))
	return reply
}

func requireOrder(t *testing.T, m *manager, want sessionOrder) {
	t.Helper()
	reply := orderRequest(m, "GET", "")
	var got sessionOrder
	if err := json.Unmarshal(reply.Body.Bytes(), &got); reply.Code != 200 || err != nil {
		t.Fatalf("GET /api/order: status=%d body=%s err=%v", reply.Code, reply.Body, err)
	}
	if !reflect.DeepEqual(got, normalizeSessionOrder(want)) {
		t.Fatalf("GET /api/order = %s, want %+v", reply.Body, want)
	}
}

func TestSessionOrderPersistence(t *testing.T) {
	m := testManager(t)

	empty := normalizeSessionOrder(sessionOrder{})
	requireOrder(t, m, empty)
	var changes int
	if err := m.store.db.QueryRow("SELECT total_changes()").Scan(&changes); err != nil {
		t.Fatal(err)
	}

	// 非法 JSON 一律 400，且不改动磁盘。
	for _, invalid := range []string{`{`, `{"workspaces":"x"}`, `{"sessions":{"a":1}}`, `[]`} {
		if reply := orderRequest(m, "PUT", invalid); reply.Code != 400 {
			t.Fatalf("invalid PUT %q returned %d: %s", invalid, reply.Code, reply.Body)
		}
	}
	requireOrder(t, m, empty)
	var after int
	if err := m.store.db.QueryRow("SELECT total_changes()").Scan(&after); err != nil || after != changes {
		t.Fatalf("GET or invalid PUT wrote to store: %d → %d: %v", changes, after, err)
	}

	// PUT 后 GET 持久化：响应与磁盘均为规范化形态（0600 权限）。
	put := orderRequest(m, "PUT", `{"workspaces":["/tmp","/home/u/a","/home/u/a",""],
		"sessions":{"":["","s1","s1","s2"],"/tmp":["t1","t1"],"gone":[]}}`)
	if put.Code != 200 {
		t.Fatalf("PUT returned %d: %s", put.Code, put.Body)
	}
	var saved sessionOrder
	if err := json.Unmarshal(put.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Workspaces) != 2 || saved.Workspaces[0] != "/home/u/a" || saved.Workspaces[1] != "" {
		t.Fatalf("PUT reply kept junk workspaces: %+v", saved.Workspaces)
	}
	if len(saved.Sessions) != 2 {
		t.Fatalf("PUT reply kept empty-array key: %+v", saved.Sessions)
	}
	if ids := saved.Sessions["/tmp"]; len(ids) != 1 || ids[0] != "t1" {
		t.Fatalf("PUT reply /tmp ids: %+v", ids)
	}
	if ids := saved.Sessions[""]; len(ids) != 2 || ids[0] != "s1" || ids[1] != "s2" {
		t.Fatalf("PUT reply kept junk ids: %+v", ids)
	}
	requireOrder(t, m, saved)
	if err := m.close(); err != nil {
		t.Fatal(err)
	}
	m.store = testStore(t, filepath.Dir(m.store.path))
	got, err := m.store.loadOrder()
	if err != nil || !reflect.DeepEqual(got, saved) {
		t.Fatalf("reopened database order = %+v, want %+v: %v", got, saved, err)
	}
	requireOrder(t, &manager{store: m.store, order: got}, saved)

	// 超过 64KiB 上限的请求体 400。
	big := `{"workspaces":["` + strings.Repeat("w", maxOrderBody) + `"]}`
	if reply := orderRequest(m, "PUT", big); reply.Code != 400 {
		t.Fatalf("oversized PUT returned %d", reply.Code)
	}

	// Fail after both DELETEs and the new workspace insert have run.
	if _, err := m.store.db.Exec(`CREATE TRIGGER fail_order BEFORE INSERT ON session_order
		BEGIN SELECT RAISE(ABORT, 'fixture order failure'); END`); err != nil {
		t.Fatal(err)
	}
	if reply := orderRequest(m, "PUT", `{"workspaces":["/x"],"sessions":{"/x":["id"]}}`); reply.Code != 500 {
		t.Fatalf("write failure returned %d: %s", reply.Code, reply.Body)
	}
	requireOrder(t, m, saved)
	got, err = m.store.loadOrder()
	if err != nil || !reflect.DeepEqual(got, saved) {
		t.Fatalf("failed transaction changed order = %+v: %v", got, err)
	}
}

func TestSessionOrderConcurrentAccess(t *testing.T) {
	m := testManager(t)
	var concurrent sync.WaitGroup
	for i := range 8 {
		i := i
		concurrent.Go(func() {
			for range 20 {
				body := `{"workspaces":["/w` + string(rune('a'+i)) + `"],"sessions":{"":["s` + string(rune('a'+i)) + `"]}}`
				if reply := orderRequest(m, "PUT", body); reply.Code != 200 {
					t.Errorf("concurrent PUT: %d %s", reply.Code, reply.Body)
					return
				}
				if reply := orderRequest(m, "GET", ""); reply.Code != 200 {
					t.Errorf("concurrent GET: %d %s", reply.Code, reply.Body)
					return
				}
			}
		})
	}
	concurrent.Wait()
	// orderMu 串行化落盘与内存更新：最终磁盘与内存一致，且只含规范化数据。
	requireOrder(t, m, m.currentOrder())
	onDisk, err := m.store.loadOrder()
	if err != nil || !reflect.DeepEqual(onDisk, m.currentOrder()) {
		t.Fatalf("disk order %+v differs from live order %+v: %v", onDisk, m.currentOrder(), err)
	}
	if len(onDisk.Workspaces) != 1 || len(onDisk.Sessions[""]) != 1 ||
		onDisk.Workspaces[0] != "/w"+strings.TrimPrefix(onDisk.Sessions[""][0], "s") {
		t.Fatalf("disk order mixed different PUTs: %+v", onDisk)
	}
}
