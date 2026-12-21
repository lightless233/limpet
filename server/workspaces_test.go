package main

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
			if err := m.store.saveSession("t1", "", "/project", time.Now()); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			m.openWorkspaces["/project"] = time.Now()
			m.mu.Unlock()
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
			open, err := m.store.loadOpenWorkspaces()
			if err != nil || (len(open) == 0) != (tc.status == 200) || (len(m.currentOrder().Workspaces) == 0) != (tc.status == 200) {
				t.Fatal(open, err, m.currentOrder())
			}
		})
	}
}
