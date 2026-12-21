package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWorkspaceClose(t *testing.T) {
	for _, tc := range []struct {
		mode   string
		status int
		kills  int32
	}{
		{"cascade", 409, 0}, {"added", 409, 0}, {"outlive", 200, 1}, {"partial", 503, 2}, {"late", 409, 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			parent := terminal("t1", "/old")
			parent["foreground"] = params{"cwd": "/project"}
			child := terminal("t2", "/other")
			child["parent"] = "t1"
			child["die_with_parent"] = tc.mode == "cascade"
			child["name"] = "child"
			grand := terminal("t3", "/other")
			grand["parent"] = "t2"
			grand["die_with_parent"] = tc.mode != "partial"
			if tc.mode == "partial" || tc.mode == "added" {
				child["cwd"] = "/project"
			}
			m, _, c := startMock(t, parent, child, grand)
			if _, err := m.saveOrder(sessionOrder{Workspaces: []string{"/project"}, Sessions: map[string][]string{"/project": {"t1"}}}); err != nil {
				t.Fatal(err)
			}
			var kills atomic.Int32
			respond(t, c, func(req mockRequest) any {
				switch req.Method {
				case "terminal.list":
					terms := []params{parent, child, grand}
					if kills.Load() > 0 {
						terms = []params{child, grand}
						if tc.mode == "late" {
							terms = append(terms, terminal("t4", "/project"))
						}
					}
					return params{"terminals": terms}
				case "terminal.get":
					if req.Params.Terminal == "t2" {
						return child
					}
					return parent
				case "terminal.kill":
					kills.Add(1)
					if req.Params.Terminal == "t2" {
						return "invalid reply"
					}
					return params{"address": "t1", "state": "finished"}
				}
				t.Errorf("unexpected %s", req.Method)
				return nil
			})
			body := `{"key":"/project","expectedSessionIds":["t1"]}`
			if tc.mode == "partial" {
				body = strings.Replace(body, `"t1"`, `"t1","t2"`, 1)
			}
			r := request(m, "POST", "workspaces/close", body)
			requireHTTP(t, r, tc.status)
			if kills.Load() != tc.kills {
				t.Fatal(kills.Load())
			}
			if tc.mode == "cascade" {
				requireHTTP(t, r, 409, "child (t2)", "t3")
			}
			if tc.mode == "partial" {
				requireHTTP(t, r, 503, `"closedIds":["t1"]`, `"failedIds":["t2"]`)
			}
			saved, err := m.store.loadOrder()
			if err != nil || (len(saved.Workspaces) == 0 && len(saved.Sessions) == 0) != (tc.status == 200) || (len(m.currentOrder().Workspaces) == 0) != (tc.status == 200) {
				t.Fatal(saved, err, m.currentOrder())
			}
		})
	}
}

func TestDynamicWorkspaceKeys(t *testing.T) {
	home := t.TempDir()
	for _, dir := range []string{".git", "plain", "repo/.git/objects", "repo/src", "repo/module/src", "linked/src", "repo/blocked"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"repo/module", "linked"} {
		writeStoreFixture(t, filepath.Join(home, dir, ".git"), "gitdir: ../metadata")
	}
	if err := os.Symlink(filepath.Join(home, "repo/src"), filepath.Join(home, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(home, "repo/blocked"), 0); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{"~": "", "": "", "~/plain": "~/plain", "~/repo/src": "~/repo", "~/alias": "~/repo", "~/repo/module/src": "~/repo/module", "~/linked/src": "~/linked", "~/repo/.git/objects": "~/repo/.git/objects", "~/repo/missing": "~/repo/missing", "/tmp": "/tmp", "/tmp/sub": "/tmp/sub"}
	if os.Geteuid() != 0 {
		cases["~/repo/blocked"] = "~/repo/blocked"
	}
	for raw, want := range cases {
		if got, err := resolveWorkspaceKey(raw, home); err != nil || got != want {
			t.Errorf("%q: got %q want %q: %v", raw, got, want, err)
		}
	}
	if got, err := normalizeWorkspaceKey("~/alias", home); err != nil || got != "~/alias" {
		t.Fatal(got, err)
	}
}

func TestWorkspaceHistoryAndClose(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, dir := range []string{"repo/.git", "repo/src", "other", "deleted/.git"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	live := terminal("t1", home)
	live["foreground"] = params{"cwd": home + "/repo/src"}
	old := terminal("t2", home+"/repo")
	old["created_ms"] = 1
	finished := terminal("t3", home+"/other")
	finished["state"] = "finished"
	finished["finished_ms"] = 5
	finished["foreground"] = params{"cwd": home}
	live["status_ms"] = 10
	m, _, c := startMock(t, live)
	var kills atomic.Int32
	respond(t, c, func(req mockRequest) any {
		switch req.Method {
		case "terminal.list":
			if kills.Load() > 0 {
				return params{"terminals": []params{}}
			}
			return params{"terminals": []params{live, old, finished, terminal("t4", home+"/deleted/gone"), terminal("t5", home)}}
		case "terminal.get":
			if req.Params.Terminal == "t1" {
				return live
			}
			return old
		case "terminal.kill":
			kills.Add(1)
			return params{"address": req.Params.Terminal, "state": "finished"}
		}
		return nil
	})
	requireHTTP(t, request(m, "GET", "workspaces", ""), 200, `["~/repo","~/other"]`)
	requireHTTP(t, request(m, "POST", "workspaces/close", `{"key":"~/repo","expectedSessionIds":["t1","t3"]}`), 409)
	if kills.Load() != 0 {
		t.Fatal("killed replacement")
	}
	requireHTTP(t, request(m, "POST", "workspaces/close", `{"key":"~/repo","expectedSessionIds":["t1","t2","gone"]}`), 200, `"removed":true`, `"closedIds":["t1","t2"]`)
}

func TestPendingLinkedWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, dir := range []string{"repo/.git", "repo/sub"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(home+"/repo/sub", home+"/alias"); err != nil {
		t.Fatal(err)
	}
	live := terminal("t1", home+"/repo")
	m, _, c := startMock(t, live)
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- request(m, "POST", "term", `{"cwd":"~/alias"}`) }()
	run := mockRPC(t, c, "terminal.run")
	go func() {
		result <- request(m, "POST", "workspaces/close", `{"key":"~/repo","expectedSessionIds":["t1"]}`)
	}()
	answer(t, c, mockRPC(t, c, "terminal.list"), params{"terminals": []params{live}})
	requireHTTP(t, <-result, 409, "正在启动")
	answer(t, c, run, terminal("t2", home+"/alias"))
	requireHTTP(t, <-result, 200)
}

func TestListObservationOrder(t *testing.T) {
	for _, mode := range []string{"list", "snapshot", "foreground"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			term := func(dir string) params {
				item := terminal("t1", home)
				item["foreground"] = params{"pid": 99999999, "name": "sh", "cwd": home + dir}
				return item
			}
			m, _, c := startMock(t, term("/a"))
			sub := m.subscribeEvents()
			defer m.unsubscribeEvents(sub)
			<-sub.queue
			<-sub.queue
			result := make(chan *httptest.ResponseRecorder, 1)
			get := func() { result <- request(m, "GET", "term", "") }
			go get()
			slow := mockRPC(t, c, "terminal.list")
			want := `"workspace":"~/a"`
			switch mode {
			case "list":
				go get()
				answer(t, c, mockRPC(t, c, "terminal.list"), params{"terminals": []params{term("/a")}})
				requireHTTP(t, <-result, 200, want)
			case "snapshot":
				msg, _ := json.Marshal(params{"method": "snapshot", "params": params{"seq": 2, "terminals": []params{term("/a")}}})
				notifyCore(t, c, "{\"method\":\"missed\",\"params\":{}}\n"+string(msg)+"\n")
				<-sub.queue
				<-sub.queue
			case "foreground":
				msg, _ := json.Marshal(params{"method": "event", "params": params{"type": "foreground", "terminal": "t1", "seq": 1, "data": term("")["foreground"]}})
				notifyCore(t, c, string(msg)+"\n")
				want = `"workspace":""`
				<-sub.queue
			}
			answer(t, c, slow, params{"terminals": []params{term("/b")}})
			requireHTTP(t, <-result, 200, want)
			select {
			case extra := <-sub.queue:
				t.Fatalf("unexpected broadcast %+v", extra)
			default:
			}
		})
	}
}

func TestCreateSpaceSelection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, dir := range []string{"repo/.git", "repo/sub"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	candidate := func(id, parent string, created, active int) params {
		item := terminal(id, home+"/repo")
		item["parent"], item["created_ms"], item["status_ms"] = parent, created, active
		item["status"] = params{"state": "working"}
		item["labels"] = params{"herdr.space": "space-" + id, "herdr.tab": "old"}
		return item
	}
	child := candidate("t1", "t9", 90, 100)
	root := candidate("t5", "", 20, 30)
	recent := candidate("t4", "", 10, 40)
	newer := candidate("t3", "", 15, 40)
	tie := candidate("t2", "", 15, 40)
	other := candidate("t9", "", 100, 100)
	other["cwd"] = home
	for _, tc := range []struct {
		name, want string
		terms      []params
	}{
		{"child", "t1", []params{child}},
		{"root", "t5", []params{child, root}},
		{"activity", "t4", []params{root, recent}},
		{"created", "t3", []params{recent, newer}},
		{"id", "t2", []params{newer, tie}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, c := startMock(t, append(tc.terms, other)...)
			respond(t, c, func(req mockRequest) any {
				if req.Method != "terminal.run" || len(req.Params.Labels) != 1 || req.Params.Labels["herdr.space"] != "space-"+tc.want {
					t.Errorf("unexpected run %+v", req)
				}
				return terminal("t6", home+"/repo/sub")
			})
			requireHTTP(t, request(m, "POST", "term", `{"cwd":"~/repo/sub","preset":"shell"}`), 200)
		})
	}
}

func TestCreateFreshSpace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	m, _, c := startMock(t)
	valid := regexp.MustCompile(`^sp[0-9a-f]{32}$`)
	var previous string
	for i, body := range []string{`{}`, `{"preset":"shell"}`, `{"preset":"agy"}`, `{"preset":"codex"}`} {
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() { result <- request(m, "POST", "term", body) }()
		run := mockRPC(t, c, "terminal.run")
		labels := run.Params.Labels
		space := labels["herdr.space"]
		if len(labels) != 1 || !valid.MatchString(space) || space == previous {
			t.Errorf("invalid labels %v, previous %q", labels, previous)
		}
		previous = space
		live := terminal([]string{"t1", "t2", "t3", "t4"}[i], home)
		if i == 0 {
			live["state"] = "finished"
		}
		if i == 1 {
			live["labels"] = params{"herdr.space": "  "}
		}
		answer(t, c, run, live)
		requireHTTP(t, <-result, 200)
	}
}
