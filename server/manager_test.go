package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testManager(t *testing.T) *manager {
	t.Helper()
	t.Setenv("LIMPET_HOME", t.TempDir())
	m, err := newManager()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.close(); err != nil {
			t.Error(err)
		}
	})
	return m
}

func connectMock(t *testing.T, m *manager, l *net.UnixListener, terms []params) *coreConn {
	t.Helper()
	c := acceptCore(t, l)
	answer(t, c, mockRPC(t, c, "events.subscribe"), params{"channel": 7, "terminals": terms})
	deadline := time.Now().Add(2 * time.Second)
	for m.backend() == nil {
		if time.Now().After(deadline) {
			t.Fatal("subscription not ready")
		}
		time.Sleep(time.Millisecond)
	}
	return c
}

func startMock(t *testing.T, terms ...params) (*manager, *net.UnixListener, *coreConn) {
	t.Helper()
	l := mockListener(t)
	m := testManager(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); supervise(ctx, m.socket, m) }()
	t.Cleanup(func() { cancel(); <-done })
	if terms == nil {
		terms = []params{}
	}
	return m, l, connectMock(t, m, l, terms)
}

func respond(t *testing.T, c *coreConn, fn func(mockRequest) any) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { c.Close(); <-done })
	go func() {
		defer close(done)
		for {
			f, err := c.read()
			if err != nil {
				return
			}
			if f.channel == 7 && f.kind == coreCredit {
				if len(f.data) != 4 {
					t.Errorf("bad CREDIT %x", f.data)
				}
				continue
			}
			var req mockRequest
			if err = json.Unmarshal(f.data, &req); err != nil {
				t.Error(err)
				return
			}
			result := fn(req)
			response := params{"id": req.ID, "result": result}
			if result == nil {
				response = params{"id": req.ID, "error": params{"data": params{"kind": "not_found"}}}
			}
			b, err := json.Marshal(response)
			if err != nil {
				t.Error(err)
				return
			}
			if err = c.send(0, 0, b); err != nil {
				return
			}
		}
	}()
}

func terminal(id, cwd string) params {
	return params{"address": id, "cwd": cwd, "argv": []string{"/bin/sh"}, "state": "live", "cols": 100, "rows": 30}
}

func projectManager(t *testing.T, dirs map[string]string) *manager {
	t.Helper()
	m, _, c := startMock(t)
	respond(t, c, func(req mockRequest) any {
		if dir, ok := dirs[req.Params.Terminal]; ok {
			return terminal(req.Params.Terminal, dir)
		}
		return nil
	})
	return m
}

func request(m *manager, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	m.handler().ServeHTTP(rec, httptest.NewRequest(method, "/api/"+path, strings.NewReader(body)))
	return rec
}

func requireHTTP(t *testing.T, rec *httptest.ResponseRecorder, status int, parts ...string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("HTTP %d want %d: %s", rec.Code, status, rec.Body)
	}
	for _, part := range parts {
		if !strings.Contains(rec.Body.String(), part) {
			t.Fatalf("missing %s in %s", part, rec.Body)
		}
	}
}

func TestTerminalProjection(t *testing.T) {
	var term coreTerminal
	if err := json.Unmarshal([]byte(`{"address":"ta","name":"core","parent":"t4","template":"dev","argv":["/bin/sh"],"created_ms":100,"status_ms":200,"labels":{"where":"place","herdr.session_title":"label","herdr.seen":"2"},"turn":4,"status":{"title":"title","state":"blocked","kind":"question","progress":0,"msg":"a\u202eb\nc","app":"codex"}}`), &term); err != nil {
		t.Fatal(err)
	}
	check := func(custom, want string) {
		v := projectTerminal(term, custom, terminalIdentity{})
		if v.Name != want || v.Harness != "" || v.Parent != "t4" || v.Template != "dev" || v.Status.App != "codex" || v.Status.Message != "ab c" || v.Status.Progress == nil || v.SeenSeq != 2 || v.AttentionSeq != 4 || v.LastActive.UnixMilli() != 200 {
			t.Fatalf("view %+v", v)
		}
	}
	check("my\nname", "my name")
	check("", "core")
	term.Name = ""
	check("", "label")
	delete(term.Labels, "herdr.session_title")
	check("", "title")
	term.Status.Title = ""
	check("", "place")
	delete(term.Labels, "where")
	check("", "sh (ta)")
	bunTerm := coreTerminal{Address: "tb", CreatedMS: 100}
	bunTerm.Foreground.Name = "bun"
	bunTerm.Foreground.Argv = []string{"bun", "/home/user/.local/bin/omp"}
	if v := projectTerminal(bunTerm, "", terminalIdentity{}); v.Cmd != "omp" || v.Harness != "" {
		t.Fatalf("bun wrapper view %+v", v)
	}
	if len([]rune(cleanStatusMessage(strings.Repeat("中", 130)))) != 120 {
		t.Fatal("message length")
	}
}

func TestHarnessProcessEvidence(t *testing.T) {
	dir := t.TempDir()
	for name, target := range map[string]string{"limpet": "/bin/sh", "limpet-server": "/bin/sh", "agy": "/bin/cat", "codex": "/bin/cat"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, harness string
		cmd           []string
	}{
		{"shell", "codex", []string{"/bin/sh", "-c", `./codex; :`}},
		{"legacy", "agy", []string{"./limpet", "-c", `./limpet-server -c './agy; :'; :`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), tc.cmd[0], tc.cmd[1:]...)
			cmd.Dir = dir
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				stdin.Close()
				if err := cmd.Wait(); err != nil {
					t.Error(err)
				}
			}()
			deadline := time.Now().Add(time.Second)
			for {
				harness, pid := foregroundHarness(cmd.Process.Pid)
				if harness == tc.harness {
					if harness == "agy" && (pid <= 0 || pid == cmd.Process.Pid) {
						t.Fatalf("wrong agy pid %d", pid)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("missing %s via %s", tc.harness, tc.name)
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

func TestCommandsAndNameReservation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	live := terminal("t1", home)
	live["labels"] = params{"herdr.space": "home", "herdr.tab": "old"}
	m, _, c := startMock(t, live)
	posted := make(chan *httptest.ResponseRecorder, 1)
	go func() { posted <- request(m, "POST", "term", `{"preset":"codex","name":"reserved"}`) }()
	run := mockRPC(t, c, "terminal.run")
	if !run.Params.Keep || !run.Params.NoParent || !filepath.IsAbs(run.Params.Argv[0]) || run.Params.Argv[2] != "exec codex --no-daemon --yolo" {
		t.Fatal(run)
	}
	requireHTTP(t, request(m, "POST", "term", `{"name":"reserved"}`), 409)
	go func() { posted <- request(m, "POST", "term/t1/rename", `{"name":"reserved"}`) }()
	answer(t, c, mockRPC(t, c, "terminal.get"), live)
	requireHTTP(t, <-posted, 409)
	answer(t, c, run, terminal("t2", "/tmp"))
	requireHTTP(t, <-posted, 200, `"id":"t2"`, `"name":"reserved"`)
	respond(t, c, func(req mockRequest) any {
		switch req.Method {
		case "templates.list":
			return params{"templates": []params{{"name": "codex", "description": "test"}}}
		case "terminal.run":
			if len(req.Params.Labels) != 1 || req.Params.Labels["herdr.space"] != "home" {
				t.Errorf("template labels %v", req.Params.Labels)
			}
			if !slices.Equal(req.Params.Argv, []string{"codex", "task"}) {
				t.Errorf("argv %v", req)
			}
			result := terminal("t3", "/tmp")
			result["template"] = "codex"
			result["first_message"] = params{"sent": false, "reason": "busy"}
			return result
		case "terminal.get":
			return live
		default:
			t.Errorf("unexpected %s", req.Method)
			return nil
		}
	})
	requireHTTP(t, request(m, "GET", "templates", ""), 200, `"description":"test"`)
	for _, body := range []string{`{"template":"unknown"}`, `{"preset":"agy","template":"codex"}`, `{"task":"x"}`} {
		requireHTTP(t, request(m, "POST", "term", body), 400)
	}
	requireHTTP(t, request(m, "POST", "term", `{"template":"codex","task":"task"}`), 200, `"firstMessage":{"sent":false,"reason":"busy"}`, `"id":"t3"`)
	requireHTTP(t, request(m, "POST", "term/t1/rename", `{"name":"reserved"}`), 409)
	requireHTTP(t, request(m, "POST", "term/t1/rename", `{"name":"local"}`), 200)
	if names, err := m.store.loadNames(); err != nil || names["t1"] != "local" {
		t.Fatal(names, err)
	}
}

func TestSeenSerialized(t *testing.T) {
	live := terminal("t1", "/tmp")
	live["turn"] = 8
	m, _, c := startMock(t, live)
	replies := make(chan *httptest.ResponseRecorder, 2)
	go func() { replies <- request(m, "POST", "term/t1/seen", `{"turn":90}`) }()
	answer(t, c, mockRPC(t, c, "terminal.get"), live)
	label := mockRPC(t, c, "terminal.label")
	if label.Params.Labels["herdr.seen"] != "8" {
		t.Fatal(label)
	}
	go func() { replies <- request(m, "POST", "term/t1/seen", `{"turn":4}`) }()
	notifyCore(t, c, `{"method":"event","params":{"type":"labels","seq":1,"terminal":"t1","data":{"labels":{"where":"new title"}}}}
`)
	live["labels"] = label.Params.Labels
	answer(t, c, label, live)
	answer(t, c, mockRPC(t, c, "terminal.get"), live)
	for range 2 {
		requireHTTP(t, <-replies, 200, `"seenSeq":8`)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if v := m.sessions["t1"].view; v.Name != "new title" || v.SeenSeq != 8 {
		t.Fatalf("concurrent labels lost: %+v", v)
	}
}

func TestFreshForegroundAndHistory(t *testing.T) {
	first, next, past := t.TempDir(), t.TempDir(), t.TempDir()
	m, _, c := startMock(t, terminal("t1", first))
	var changed atomic.Bool
	respond(t, c, func(req mockRequest) any {
		term := terminal("t1", first)
		if changed.Load() {
			term["foreground"] = params{"cwd": next}
		}
		if req.Method == "terminal.get" {
			return term
		}
		history := terminal("t2", past)
		history["state"] = "finished"
		return params{"terminals": []params{term, history, terminal("vps/t3", first)}}
	})
	h := m.handler()
	before := projectJSON(t, projectHTTP(t, h, "t1", "project", nil, 200))
	changed.Store(true)
	rec := request(m, "GET", "term", "")
	requireHTTP(t, rec, 200, next)
	if strings.Contains(rec.Body.String(), first) || strings.Contains(rec.Body.String(), past) {
		t.Fatal(rec.Body)
	}
	after := projectJSON(t, projectHTTP(t, h, "t1", "project", nil, 200))
	if after["projectKey"] == before["projectKey"] || after["cwdDisplay"] != next {
		t.Fatal(after)
	}
	stale := projectHTTP(t, h, "t1", "files", map[string][]string{"root": {before["projectKey"].(string)}}, 409)
	requireHTTP(t, stale, 409, "project_changed")
	requireHTTP(t, request(m, "GET", "workspaces", ""), 200, past, next)
	requireHTTP(t, request(m, "GET", "workspaces/open", ""), 404)
}

func TestLocalAddressesAndTerminalCleanup(t *testing.T) {
	term := terminal("t1", "/tmp")
	m, _, c := startMock(t, term)
	respond(t, c, func(req mockRequest) any {
		if req.Method != "terminal.get" {
			t.Errorf("unexpected operation %s", req.Method)
		}
		switch req.Params.Terminal {
		case "t1":
			return term
		case "t2":
			return params{"address": "t2", "state": "finished"}
		case "t3":
			return terminal("t4", "/tmp")
		case "t5":
			return nil
		default:
			t.Errorf("non-local id passed to RPC %q", req.Params.Terminal)
			return nil
		}
	})
	for _, id := range []string{"invalid", "vps%2Ft1", "t3", "t5"} {
		requireHTTP(t, request(m, "POST", "term/"+id+"/close", ""), 404)
	}
	requireHTTP(t, request(m, "POST", "term/t2/close", ""), 200)
	requireHTTP(t, request(m, "POST", "term/t1/rename", `{"name":"local"}`), 200)
	m.change(coreEvent{Type: "removed", Terminal: "t1"})
	if names, err := m.store.loadNames(); err != nil || len(names) > 0 {
		t.Fatal(names, err)
	}
}

func TestTemplateMismatchAndPresetArguments(t *testing.T) {
	m, _, c := startMock(t)
	respond(t, c, func(req mockRequest) any {
		if req.Method == "templates.list" {
			return params{"templates": []params{{"name": "agy"}}}
		}
		if req.Method != "terminal.run" {
			t.Errorf("unexpected %s", req.Method)
		}
		if len(req.Params.Argv) == 0 {
			if !req.Params.Keep {
				t.Error("shell keep missing")
			}
			return terminal("t1", "/tmp")
		}
		if req.Params.Argv[0] == "agy" {
			return terminal("t2", "/tmp")
		}
		if !req.Params.Keep || !filepath.IsAbs(req.Params.Argv[0]) || req.Params.Argv[2] != "exec agy --dangerously-skip-permissions" {
			t.Errorf("preset %v", req)
		}
		return terminal("t3", "/tmp")
	})
	requireHTTP(t, request(m, "POST", "term", `{"template":"agy","name":"free"}`), 502, "t2")
	requireHTTP(t, request(m, "POST", "term", `{"preset":"agy","name":"free"}`), 200, "t3")
	requireHTTP(t, request(m, "POST", "term", "{}"), 200, "t1")
}

func TestInvalidTemplateFiltered(t *testing.T) {
	m, _, c := startMock(t)
	respond(t, c, func(req mockRequest) any {
		if req.Method != "templates.list" {
			t.Errorf("unexpected %s", req.Method)
			return nil
		}
		return params{"templates": []params{{"name": "invalid", "command": "", "error": "parse failed"}, {"name": "ok", "description": "valid"}}}
	})
	rec := request(m, "GET", "templates", "")
	requireHTTP(t, rec, 200, `"name":"ok"`)
	if strings.Contains(rec.Body.String(), "invalid") {
		t.Errorf("broken template exposed: %s", rec.Body)
	}
	requireHTTP(t, request(m, "POST", "term", `{"template":"invalid"}`), 400)
}

func TestListWhileEventsArrive(t *testing.T) {
	for _, mode := range []string{"status", "snapshot"} {
		t.Run(mode, func(t *testing.T) {
			term := terminal("t1", "/old")
			m, _, c := startMock(t, term)
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() { result <- request(m, "GET", "term", "") }()
			list := mockRPC(t, c, "terminal.list")
			if mode == "status" {
				notifyCore(t, c, `{"method":"event","params":{"type":"status","seq":1,"terminal":"t1","data":{"status":{"state":"working"}}}}
`)
				term["foreground"] = params{"cwd": "/new"}
				answer(t, c, list, params{"terminals": []params{term, terminal("t2", "/tmp")}})
				requireHTTP(t, <-result, 200, `"id":"t2"`, `"state":"working"`, `"cwd":"/new"`)
			} else {
				notifyCore(t, c, `{"method":"missed","params":{}}
{"method":"snapshot","params":{"seq":3,"terminals":[]}}
`)
				answer(t, c, list, params{"terminals": []params{term}})
				requireHTTP(t, <-result, 200, "[]")
				m.mu.Lock()
				defer m.mu.Unlock()
				if m.sessions["t1"] != nil {
					t.Fatal("snapshot deletion reversed")
				}
			}
		})
	}
}

func TestFinishedRunLeavesNoName(t *testing.T) {
	m, _, c := startMock(t)
	respond(t, c, func(req mockRequest) any {
		if req.Method != "terminal.run" {
			t.Errorf("unexpected %s", req.Method)
		}
		return params{"address": "t1", "state": "finished"}
	})
	requireHTTP(t, request(m, "POST", "term", `{"name":"short"}`), 200, `"id":"t1"`)
	m.mu.Lock()
	defer m.mu.Unlock()
	if names, err := m.store.loadNames(); err != nil || len(names) != 0 || len(m.names) != 0 {
		t.Fatalf("saved %v / %v: %v", names, m.names, err)
	}
}

func TestProjectedActivity(t *testing.T) {
	m := testManager(t)
	update := func(id, state string, ms int64, turn uint64, want int64) {
		t.Helper()
		term := coreTerminal{Address: id, CreatedMS: 100, StatusMS: ms, Turn: turn, Labels: map[string]string{"herdr.seen": "1"}}
		if state != "" {
			if err := json.Unmarshal([]byte(`{"progress":50,"msg":"progress","title":"agent"}`), &term.Status); err != nil {
				t.Fatal(err)
			}
			term.Status.State = state
		}
		if got := m.updateLocked(term, false).view.LastActive.UnixMilli(); got != want {
			t.Fatalf("%s state=%q ms=%d turn=%d got %d want %d", id, state, ms, turn, got, want)
		}
	}
	update("t1", "", 200, 0, 100)
	update("t2", "idle", 200, 0, 100)
	update("t3", "working", 50, 0, 100)
	update("t1", "working", 210, 0, 210)
	update("t1", "working", 220, 0, 210)
	update("t1", "working", 230, 1, 230)
	update("t1", "idle", 240, 1, 230)
	update("t1", "", 250, 1, 230)
	for _, state := range []string{"working", "done", "blocked", "error"} {
		update(state, state, 300, 1, 300)
		if state == "working" {
			continue
		}
		update(state, "working", 310, 1, 310)
		update(state, state, 320, 2, 320)
		update(state, state, 330, 2, 330)
		update(state, state, 310, 3, 330)
		term := m.sessions[state].term
		term.Labels = map[string]string{"herdr.seen": "3"}
		if got := m.updateLocked(term, false).view.LastActive.UnixMilli(); got != 330 {
			t.Fatalf("seen changed activity to %d", got)
		}
	}
}
