package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func workspaceRequest(t *testing.T, m *manager, body string, wantStatus int) workspaceCloseResult {
	t.Helper()
	r := httptest.NewRecorder()
	m.handler().ServeHTTP(r, httptest.NewRequest("POST", "/api/workspaces/close", strings.NewReader(body)))
	if r.Code != wantStatus {
		t.Fatalf("close %s: status=%d, want %d, body=%s", body, r.Code, wantStatus, r.Body)
	}
	var result workspaceCloseResult
	if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestWorkspaceFinalActivityAfterEarlyEnd(t *testing.T) {
	m := testManager(t)
	home := filepath.Dir(m.workersDir)
	t.Setenv("HOME", home)
	id := newID()
	key := "~/project"
	initial := time.UnixMilli(1780000000123).UTC()
	final := initial.Add(127 * time.Millisecond)
	m.mu.Lock()
	if err := m.registerSessionLocked(id, regEntry{Name: "test", Cwd: filepath.Join(home, "project"), CreatedAt: initial}); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	h := &workerHandle{uuid: id, lastActive: initial, socketPath: filepath.Join(m.workersDir, id+".sock")}
	m.sessions[id] = h
	m.markEnded(id, h)
	m.mu.Unlock()

	ended := controlRequest{Op: "ended", UUID: id, LastActive: final.UnixMilli()}
	if r := testControl(t, m, ended); r.Error != "" {
		t.Fatal(r.Error)
	}
	var nanos int64
	if err := m.store.db.QueryRow("SELECT updated_at FROM open_workspaces WHERE workspace_key=?", key).Scan(&nanos); err != nil || nanos != final.UnixNano() {
		t.Fatalf("收尾更新 = %d, %v; want %d", nanos, err, final.UnixNano())
	}
	workspaceRequest(t, m, `{"key":"~/project"}`, 200)
	if r := testControl(t, m, ended); r.Error != "" {
		t.Fatal(r.Error)
	}
	onDisk, err := m.store.loadOpenWorkspaces()
	if err != nil || len(onDisk) != 0 || len(m.openWorkspaces) != 0 {
		t.Fatalf("已关闭工作区被补报复活: SQLite=%v, cache=%v, err=%v", onDisk, m.openWorkspaces, err)
	}
}

func TestWorkspaceMigrationAndColdRecovery(t *testing.T) {
	m := testManager(t)
	home := filepath.Dir(m.workersDir)
	t.Setenv("HOME", home)
	t.Setenv("LIMPET_HOME", home)
	for _, name := range []string{"project", "history-only"} {
		if err := os.Mkdir(filepath.Join(home, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	active := createWeb(t, m, `{"cwd":"~/project","name":"active"}`)["id"]
	past := createWeb(t, m, `{"cwd":"~/history-only","name":"past"}`)["id"]
	if err := m.closeSession(past); err != nil {
		t.Fatal(err)
	}
	if _, err := m.store.db.Exec("DROP TABLE open_workspaces; PRAGMA user_version=1"); err != nil {
		t.Fatal(err)
	}
	recovered, err := newManager(launchDirect)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.close()
	var version int
	if err := recovered.store.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatalf("version=%d: %v", version, err)
	}
	if len(recovered.openWorkspaces) != 1 || !recovered.openWorkspaces["~/project"].Equal(m.registry[active].CreatedAt) {
		t.Fatalf("cold migration = %v", recovered.openWorkspaces)
	}
	if err := recovered.closeSession(active); err != nil {
		t.Fatal(err)
	}
	delete(m.sessions, active)
	onDisk, err := recovered.store.loadOpenWorkspaces()
	if err != nil || !reflect.DeepEqual(onDisk, recovered.openWorkspaces) {
		t.Fatalf("workspace after final session close: %v, err=%v", onDisk, err)
	}
	if _, err := recovered.store.db.Exec("DROP TABLE open_workspaces"); err != nil {
		t.Fatal(err)
	}
	if s, err := openStore(recovered.store.path); err == nil {
		s.db.Close()
		t.Fatal("opened v2 without open_workspaces")
	}
}

func TestWorkspaceCloseConfirmationAndAtomicCleanup(t *testing.T) {
	m := testManager(t)
	home := filepath.Dir(m.workersDir)
	t.Setenv("HOME", home)
	homeID := createWeb(t, m, `{"name":"home"}`)["id"]
	path := filepath.Join(home, "project")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	first := createWeb(t, m, `{"cwd":"~/project","name":"first"}`)["id"]
	second := createWeb(t, m, `{"cwd":"~/project","name":"second"}`)["id"]
	exact := fmt.Sprintf(`{"key":"~/project","expectedSessionIds":[%q,%q]}`, first, second)
	for _, body := range []string{`{}`, `{"key":null}`, `{"key":"relative"}`, `{"key":"/\u0000bad"}`} {
		workspaceRequest(t, m, body, 400)
	}
	r := httptest.NewRecorder()
	m.handler().ServeHTTP(r, httptest.NewRequest("GET", "/api/workspaces/open", nil))
	var workspaces []openWorkspace
	if err := json.Unmarshal(r.Body.Bytes(), &workspaces); err != nil || len(workspaces) != 2 ||
		workspaces[0].Key != "" || workspaces[1].Key != "~/project" {
		t.Fatalf("GET open workspaces status=%d body=%s err=%v", r.Code, r.Body, err)
	}
	res := workspaceRequest(t, m, fmt.Sprintf(`{"key":%q,"expectedSessionIds":[%q]}`, path, first), 409)
	if res.Removed || len(res.ClosedIDs) != 0 || m.sessions[first] == nil || m.sessions[second] == nil {
		t.Fatalf("out-of-scope conflict = %+v", res)
	}
	pending := newID()
	m.pendingWorkspaces[pending] = "~/project"
	workspaceRequest(t, m, exact, 409)
	delete(m.pendingWorkspaces, pending)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := m.saveOrder(sessionOrder{Workspaces: []string{"", "~/project"}, Sessions: map[string][]string{"~/project": {first, second}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.store.db.Exec(`CREATE TRIGGER fail_workspace_delete BEFORE DELETE ON session_order
		BEGIN SELECT RAISE(ABORT, 'fixture cleanup failure'); END`); err != nil {
		t.Fatal(err)
	}
	res = workspaceRequest(t, m, exact, 500)
	if res.Removed || len(res.ClosedIDs) != 2 || !strings.Contains(res.Error, "fixture cleanup failure") {
		t.Fatalf("cleanup failure = %+v", res)
	}
	onDisk, err := m.store.loadOpenWorkspaces()
	order, orderErr := m.store.loadOrder()
	if err != nil || orderErr != nil || len(onDisk) != 2 || len(order.Workspaces) != 2 || len(order.Sessions["~/project"]) != 2 ||
		!reflect.DeepEqual(order, m.currentOrder()) {
		t.Fatalf("partial cleanup published: %v, %+v (%v, %v)", onDisk, order, err, orderErr)
	}
	if _, err := m.store.db.Exec("DROP TRIGGER fail_workspace_delete"); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{exact, exact, `{"key":""}`} {
		if res := workspaceRequest(t, m, body, 200); !res.Removed {
			t.Fatalf("workspace not removed: %+v", res)
		}
	}
	r = httptest.NewRecorder()
	m.handler().ServeHTTP(r, httptest.NewRequest("GET", "/api/workspaces/open", nil))
	if strings.TrimSpace(r.Body.String()) != "[]" || m.sessions[homeID] != nil ||
		len(m.order.Workspaces) != 0 || len(m.order.Sessions) != 0 {
		t.Fatalf("close left workspace or order: %s, %+v", r.Body, m.order)
	}
}

func TestWorkspaceTempCloseAndDrainingRetry(t *testing.T) {
	m := testManager(t)
	home := filepath.Dir(m.workersDir)
	t.Setenv("HOME", home)
	id := createWeb(t, m, `{"cwd":"/tmp","name":"temporary"}`)["id"]
	draining := newID()
	path := filepath.Join(m.workersDir, draining+".sock")
	var readyToClose atomic.Bool
	testProbeSocket(t, m, draining, func(req handshakeReq) handshakeAck {
		if req.Op == "kill" && readyToClose.Load() {
			_ = os.Remove(path)
			return handshakeAck{UUID: draining, Op: "kill", OK: true}
		}
		return handshakeAck{UUID: draining, Op: req.Op, OK: req.Op == "probe", Cwd: "/tmp/sub"}
	})
	h, err := m.discover(draining, "", false)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.markEnded(draining, h)
	m.mu.Unlock()
	if _, err := m.saveOrder(sessionOrder{Sessions: map[string][]string{"/tmp": {id, draining}}}); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"key":"/tmp/sub","expectedSessionIds":[%q]}`, id)
	res := workspaceRequest(t, m, body, 503)
	if res.Removed || !reflect.DeepEqual(res.ClosedIDs, []string{id}) || !reflect.DeepEqual(res.FailedIDs, []string{draining}) ||
		len(m.order.Sessions["/tmp"]) != 2 || len(res.Workspaces) != 0 {
		t.Fatalf("partial close = %+v, order = %+v", res, m.order)
	}
	readyToClose.Store(true)
	res = workspaceRequest(t, m, `{"key":"/tmp","expectedSessionIds":[]}`, 200)
	if res.Removed || !reflect.DeepEqual(res.ClosedIDs, []string{draining}) ||
		len(m.order.Sessions["/tmp"]) != 0 || len(res.Workspaces) != 0 {
		t.Fatalf("temp retry = %+v, order = %+v", res, m.order)
	}
}

func TestWorkspaceScanCannotIgnoreUnknownWorker(t *testing.T) {
	m := testManager(t)
	id := newID()
	testProbeSocket(t, m, id, func(req handshakeReq) handshakeAck {
		return handshakeAck{Op: req.Op, UUID: "wrong-worker", OK: true}
	})
	result := workspaceRequest(t, m, `{"key":"/tmp"}`, 503)
	if result.Removed || len(result.ClosedIDs) != 0 || !strings.Contains(result.Error, id) {
		t.Fatalf("scan failure = %+v", result)
	}
}

func TestWorkspaceFinalRecheckPreservesOrdering(t *testing.T) {
	m := testManager(t)
	id, pending := newID(), newID()
	testProbeSocket(t, m, id, func(req handshakeReq) handshakeAck {
		if req.Op == "kill" {
			m.mu.Lock()
			m.pendingWorkspaces[pending] = "/tmp"
			m.mu.Unlock()
			_ = os.Remove(filepath.Join(m.workersDir, id+".sock"))
		}
		return handshakeAck{UUID: id, Op: req.Op, OK: true, Cwd: "/tmp"}
	})
	if _, err := m.discover(id, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.saveOrder(sessionOrder{Sessions: map[string][]string{"/tmp": {id}}}); err != nil {
		t.Fatal(err)
	}
	result := workspaceRequest(t, m, fmt.Sprintf(`{"key":"/tmp","expectedSessionIds":[%q]}`, id), 409)
	if result.Removed || !reflect.DeepEqual(result.ClosedIDs, []string{id}) ||
		!reflect.DeepEqual(m.currentOrder().Sessions["/tmp"], []string{id}) {
		t.Fatalf("final conflict = %+v, order = %+v", result, m.currentOrder())
	}
}
