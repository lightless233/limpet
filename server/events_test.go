package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func wsRead(t *testing.T, ws *websocket.Conn, kind websocket.MessageType, parts ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	got, b, err := ws.Read(ctx)
	if err != nil || got != kind {
		t.Fatalf("WS kind %v want %v: %v %s", got, kind, err, b)
	}
	for _, s := range parts {
		if !strings.Contains(string(b), s) {
			t.Fatalf("missing %s in %s", s, b)
		}
	}
	return b
}

func TestBackendRecovery(t *testing.T) {
	m, l, c := startMock(t, params{"address": "t1", "state": "live", "parent": "t4"}, terminal("other/t2", "/"), params{"address": "t3", "state": "finished"})
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	ws, _, err := websocket.Dial(t.Context(), srv.URL+"/api/ws/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	wsRead(t, ws, 1, `"available":true`)
	b := wsRead(t, ws, 1, `"type":"snapshot"`, `"parent":"t4"`)
	if strings.Contains(string(b), "t2") || strings.Contains(string(b), "t3") {
		t.Fatal(string(b))
	}
	notifyCore(t, c, `{"method":"event","params":{"type":"labels","terminal":"t1","seq":1,"data":{"labels":{"herdr.seen":"5"}}}}
{"method":"event","params":{"type":"status","terminal":"t1","seq":2,"data":{"status":{"state":"done"},"status_ms":456}}}
{"method":"event","params":{"type":"turn","terminal":"t1","seq":3,"data":{"turn":7,"state":"done"}}}
`)
	wsRead(t, ws, 1, `"type":"status"`, `"seenSeq":5`, `"parent":"t4"`)
	wsRead(t, ws, 1, `"state":"done"`, `"updatedAt":456`)
	wsRead(t, ws, 1, `"attentionSeq":7`)
	c.Close()
	wsRead(t, ws, 1, `"available":false`)
	for _, route := range []string{"term", "templates", "ws/term/t1", "term/t1/project", "term/t1/files", "term/t1/git/status", "workspaces"} {
		requireHTTP(t, request(m, "GET", route, ""), 503, errOffline.Error())
	}
	for _, route := range []string{"term", "term/t1/rename", "term/t1/close", "term/t1/seen", "workspaces/close"} {
		requireHTTP(t, request(m, "POST", route, `{"key":""}`), 503, errOffline.Error())
	}
	c = connectMock(t, m, l, []params{terminal("t9", "/tmp")})
	wsRead(t, ws, 1, `"available":true`)
	wsRead(t, ws, 1, `"type":"snapshot"`, `"id":"t9"`)
	notifyCore(t, c, `{"method":"event","params":{"type":"finished","seq":1,"terminal":"t9"}}
`)
	wsRead(t, ws, 1, `"type":"session_ended"`, `"id":"t9"`)
}

func TestWorkspaceProjectionOnWire(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(home+"/repo/.git", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(home+"/repo/src", 0700); err != nil {
		t.Fatal(err)
	}
	m, _, c := startMock(t, terminal("t1", home))
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	var dir atomic.Value
	respond(t, c, func(req mockRequest) any {
		return params{"terminals": []params{terminal("t1", dir.Load().(string))}}
	})
	for _, tc := range []struct{ path, cwd, key string }{{"/repo/src", "~/repo/src", "~/repo"}, {"", "~", ""}} {
		ws, _, err := websocket.Dial(t.Context(), srv.URL+"/api/ws/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		wsRead(t, ws, 1, `"available":true`)
		wsRead(t, ws, 1, `"type":"snapshot"`)
		dir.Store(home + tc.path)
		fields := []string{`"cwd":"` + tc.cwd + `"`, `"workspace":"` + tc.key + `"`, `"cmd":"sh"`}
		requireHTTP(t, request(m, "GET", "term", ""), 200, fields...)
		wsRead(t, ws, 1, append(fields, `"type":"status"`)...)
		ws.CloseNow()
		m.mu.Lock()
		snapshot, err := json.Marshal(m.snapshotLocked())
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range fields {
			if !strings.Contains(string(snapshot), field) {
				t.Fatal(string(snapshot))
			}
		}
	}
}

func TestForkProjectionOnWire(t *testing.T) {
	db, _ := forkDB(t)
	forkExec(t, db, createReferences)
	forkExec(t, db, "INSERT INTO parent_references VALUES (0,?)", referenceBlob(forkRoot))
	m, _, c := startMock(t)
	m.forks.probe = func(pid int) (string, int) {
		if pid == 99999999 {
			return "agy", pid
		}
		return "", 0
	}
	term := terminal("t1", t.TempDir())
	term["foreground"] = params{"pid": 99999999}
	term["labels"] = params{"herdr.session_id": forkChild}
	term["parent"] = "t2"
	data, err := json.Marshal(term)
	if err != nil {
		t.Fatal(err)
	}
	m.change(coreEvent{Type: "created", Terminal: "t1", Data: data})
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	ws, _, err := websocket.Dial(t.Context(), srv.URL+"/api/ws/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	wsRead(t, ws, 1, `"available":true`)
	wsRead(t, ws, 1, `"type":"snapshot"`, forkChild, forkRoot, `"parent":"t2"`)
	result := make(chan *httptest.ResponseRecorder, 1)
	list := func() mockRequest {
		go func() { result <- request(m, "GET", "term", "") }()
		return mockRPC(t, c, "terminal.list")
	}
	slow := list()
	m.change(coreEvent{Type: "labels", Terminal: "t1", Data: []byte(`{"labels":{"herdr.session_id":"` + forkParent + `"}}`)})
	wsRead(t, ws, 1, `"type":"status"`, forkParent)
	answer(t, c, slow, params{"terminals": []params{term}})
	requireHTTP(t, <-result, 200, forkParent)
	slow = list()
	m.change(coreEvent{Type: "status", Terminal: "t1", Data: []byte(`{"status":{"state":"working"}}`)})
	wsRead(t, ws, 1, forkParent, "working")
	answer(t, c, slow, params{"terminals": []params{term}})
	requireHTTP(t, <-result, 200, forkRoot, forkChild, "working")
	wsRead(t, ws, 1, forkChild, forkRoot, "working")
	term["status"] = params{"state": "working"}
	same := list()
	answer(t, c, same, params{"terminals": []params{term}})
	requireHTTP(t, <-result, 200, forkChild)
	m.change(coreEvent{Type: "foreground", Terminal: "t1", Data: []byte(`{"pid":0,"name":"zsh"}`)})
	cleared := wsRead(t, ws, 1, `"harness":""`)
	if strings.Contains(string(cleared), "conversationId") || strings.Contains(string(cleared), "forkAncestors") {
		t.Fatal(string(cleared))
	}
}

func TestForkCachedProjection(t *testing.T) {
	db, _ := forkDB(t)
	forkExec(t, db, createReferences)
	forkExec(t, db, "INSERT INTO parent_references VALUES(0,?)", referenceBlob(forkRoot))
	term := terminal("t1", "/tmp")
	term["parent"] = "t2"
	term["die_with_parent"] = true
	parent := terminal("t2", t.TempDir())
	term["labels"] = params{"herdr.session_id": forkChild}
	term["turn"] = 1
	term["foreground"] = params{"pid": 99999999}
	m, _, c := startMock(t)
	var checkingList atomic.Bool
	checkingList.Store(true)
	m.forks.probe = func(pid int) (string, int) {
		if checkingList.Load() {
			if !m.mu.TryLock() {
				t.Error("list resolved under manager lock")
			} else {
				m.mu.Unlock()
			}
		}
		if pid == 99999999 {
			return "agy", pid
		}
		return "", 0
	}
	respond(t, c, func(req mockRequest) any {
		if req.Method == "terminal.list" {
			return params{"terminals": []params{term, parent}}
		}
		if req.Method == "terminal.label" {
			return params{"address": "t1", "labels": params{"herdr.seen": "1"}}
		}
		return term
	})
	requireHTTP(t, request(m, "GET", "term", ""), 200, forkRoot)
	checkingList.Store(false)
	forkExec(t, db, "DELETE FROM parent_references")
	requireHTTP(t, request(m, "POST", "term/t1/rename", `{"name":"named"}`), 200)
	requireHTTP(t, request(m, "POST", "term/t1/seen", ""), 200)
	m.change(coreEvent{Type: "status", Terminal: "t1", Data: []byte(`{"status":{"state":"working"}}`)})
	requireHTTP(t, request(m, "POST", "workspaces/close", `{"key":"`+parent["cwd"].(string)+`","expectedSessionIds":["t2"]}`), 409, "连带终止")
	m.forks.mu.Lock()
	entry := m.forks.entries[forkChild]
	m.forks.mu.Unlock()
	if len(entry.ancestors) != 1 {
		t.Fatal("unrelated operation refreshed fork cache")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if got := m.sessions["t1"].view; len(got.ForkAncestors) != 1 || got.ForkAncestors[0] != forkRoot || got.SeenSeq != 1 {
		t.Fatalf("%+v", got)
	}
}
