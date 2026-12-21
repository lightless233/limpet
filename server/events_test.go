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
