package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func testProjectGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Limpet Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Limpet Test", "GIT_COMMITTER_EMAIL=test@example.invalid", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return gitLine(out)
}

func projectHTTP(t *testing.T, handler http.Handler, id, route string, query url.Values, status int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/term/"+id+"/"+route+"?"+query.Encode(), nil)
	handler.ServeHTTP(rec, req.WithContext(t.Context()))
	if rec.Code != status {
		t.Fatalf("%s %s = %d, want %d: %s", route, query, rec.Code, status, rec.Body.String())
	}
	return rec
}

func projectJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var data map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil {
		t.Fatalf("JSON = %s: %v", rec.Body.String(), err)
	}
	return data
}

func TestProjectFilesHTTP(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	writeLaunchFixture(t, secret, "outside", 0o600)
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"sub/demo.go": "package demo\n\nvar N = 4\n", "README.md": "# Readme\n",
		"index.html": "<script>example()</script>", "tiny.svg": "<svg/>",
		"binary": "\x00\xff", "large": strings.Repeat("x", projectTextLimit+1), ".hidden": "",
	} {
		writeLaunchFixture(t, filepath.Join(root, name), value, 0o600)
	}
	for name, target := range map[string]string{
		"outside": secret, "broken": "missing", "absolute": filepath.Join(root, "sub"), "inside": "sub",
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := newID()
	now := time.Now()
	m := &manager{registry: map[string]regEntry{id: {Cwd: root, EndedAt: &now}}}
	handler := m.handler()
	meta := projectJSON(t, projectHTTP(t, handler, id, "project", nil, 200))
	key, _ := meta["projectKey"].(string)
	if len(key) != 16 || meta["isGit"] != false || meta["initialDir"] != "" {
		t.Fatalf("non-Git project = %v", meta)
	}
	request := func(route, name string, status int) *httptest.ResponseRecorder {
		return projectHTTP(t, handler, id, route, url.Values{"root": {key}, "path": {name}}, status)
	}
	list := projectJSON(t, request("files", "", 200))
	entries := list["entries"].([]any)
	if entries[0].(map[string]any)["kind"] != "dir" {
		t.Fatalf("directory sort order = %v", entries)
	}
	byName := map[string]map[string]any{}
	for _, value := range entries {
		item := value.(map[string]any)
		byName[item["name"].(string)] = item
	}
	if byName[".hidden"] != nil || byName["outside"]["outsideRoot"] != true ||
		byName["broken"]["dangling"] != true || byName["absolute"]["kind"] != "dir" {
		t.Fatalf("directory listing = %v", byName)
	}
	hidden := projectHTTP(t, handler, id, "files", url.Values{"hidden": {"1"}}, 200)
	if !strings.Contains(hidden.Body.String(), ".hidden") {
		t.Fatal("hidden file missing")
	}
	for _, name := range []string{"absolute", "inside"} {
		request("files", name, 200)
	}
	goFile := projectJSON(t, request("file", "absolute/demo.go", 200))
	if goFile["language"] != "go" || goFile["lineCount"] != float64(3) || !strings.Contains(goFile["rawUrl"].(string), "root="+key) {
		t.Fatalf("Go preview = %v", goFile)
	}
	for name, kind := range map[string]string{"README.md": "text", "tiny.svg": "image", "binary": "binary", "large": "too_large"} {
		if got := projectJSON(t, request("file", name, 200)); got["kind"] != kind || (name == "README.md" && got["isMarkdown"] != true) {
			t.Fatalf("preview %q = %v, want %s", name, got, kind)
		}
	}
	for _, route := range []string{"files", "file", "file/raw"} {
		for _, name := range []string{"../secret.txt", secret, "bad\x00name", "a\\b"} {
			request(route, name, 400)
		}
		request(route, "outside", 403)
		request(route, "broken", 404)
		t.Run(route+" FIFO", func(t *testing.T) {
			done := make(chan int, 1)
			go func() {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/term/"+id+"/"+route+"?path=fifo", nil))
				done <- rec.Code
			}()
			select {
			case status := <-done:
				if status != 400 {
					t.Fatalf("FIFO HTTP %d", status)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("open blocked on FIFO without a writer")
			}
		})
	}
	svg := request("file/raw", "tiny.svg", 200)
	html := request("file/raw", "index.html", 200)
	saveSVG := projectHTTP(t, handler, id, "file/raw", url.Values{"path": {"tiny.svg"}, "download": {"1"}}, 200)
	if svg.Body.String() != "<svg/>" || svg.Header().Get("Content-Type") != "image/svg+xml" ||
		!strings.Contains(svg.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("inline SVG response = %v %q", svg.Header(), svg.Body)
	}
	for _, rec := range []*httptest.ResponseRecorder{html, saveSVG} {
		if !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment; filename*=") ||
			rec.Header().Get("Content-Type") != "application/octet-stream" ||
			rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("attachment response = %v", rec.Header())
		}
	}
	for _, target := range []string{"sub/demo.go", "a/sub/demo.go", "file://" + filepath.Join(root, "sub/demo.go")} {
		got := projectJSON(t, projectHTTP(t, handler, id, "resolve", url.Values{"target": {target}}, 200))
		if got["exists"] != true || got["path"] != "sub/demo.go" || got["projectKey"] != key {
			t.Fatalf("resolve %q = %v", target, got)
		}
	}
	for _, target := range []string{secret, "outside", "fifo", "not-present"} {
		if got := projectJSON(t, projectHTTP(t, handler, id, "resolve", url.Values{"target": {target}}, 200)); got["exists"] != false {
			t.Fatalf("resolve %q = %v", target, got)
		}
	}
	projectHTTP(t, handler, newID(), "project", nil, 404)
	head := httptest.NewRecorder()
	handler.ServeHTTP(head, httptest.NewRequest(http.MethodHead, "/api/term/"+id+"/file/raw?path=tiny.svg", nil))
	if head.Code != http.StatusMethodNotAllowed || head.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("HEAD returned %d %v", head.Code, head.Header())
	}
}

func TestProjectGitDiscoveryHTTP(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project with trailing space ")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	testProjectGit(t, root, "init", "-b", "feature")
	separateDir := t.TempDir()
	separateGit := filepath.Join(t.TempDir(), "metadata")
	broken := t.TempDir()
	writeLaunchFixture(t, filepath.Join(broken, ".git"), "gitdir: ../does-not-exist\n", 0o600)

	rootID, subID, treeID, badID := newID(), newID(), newID(), newID()
	m := &manager{registry: map[string]regEntry{
		rootID: {Cwd: root}, subID: {Cwd: filepath.Join(root, "sub")}, treeID: {Cwd: separateDir}, badID: {Cwd: broken},
	}}
	h := m.handler()
	meta := func(id string) map[string]any { return projectJSON(t, projectHTTP(t, h, id, "project", nil, 200)) }
	first, sub := meta(rootID), meta(subID)
	if first["branch"] != "feature" || first["emptyRepo"] != true ||
		sub["rootName"] != "project with trailing space " || sub["initialDir"] != "sub" ||
		first["projectKey"] != sub["projectKey"] {
		t.Fatalf("root = %v, sub = %v", first, sub)
	}
	testProjectGit(t, separateDir, "init", "--separate-git-dir", separateGit)
	testProjectGit(t, separateDir, "commit", "--allow-empty", "-m", "initial")
	testProjectGit(t, separateDir, "checkout", "--detach", "HEAD")
	tree := meta(treeID)
	if tree["detached"] != true || tree["head"] == "" || tree["projectKey"] == first["projectKey"] {
		t.Fatalf("worktree = %v", tree)
	}
	bad := projectHTTP(t, h, badID, "project", nil, 500)
	if !strings.Contains(bad.Body.String(), "does-not-exist") {
		t.Fatalf("lost git stderr: %s", bad.Body)
	}
}

func TestProjectPTYWorkingDirectoryHTTP(t *testing.T) {
	for _, cli := range []bool{false, true} {
		t.Run(fmt.Sprintf("CLI=%t", cli), func(t *testing.T) {
			m := testManager(t)
			first, next := t.TempDir(), t.TempDir()
			testProjectGit(t, first, "init", "-b", "first")
			testProjectGit(t, next, "init", "-b", "next")
			var id string
			var fc *frameConn
			if cli {
				var socket string
				_, id, socket = startTestCLIWorker(t, filepath.Dir(m.workersDir), first, "/bin/sh", "-i")
				var ack handshakeAck
				var err error
				fc, ack, err = openWorker(socket, handshakeReq{Op: "start", UUID: id}, frameBudget)
				if err != nil || !ack.OK {
					t.Fatalf("CLI start: %+v %v", ack, err)
				}
				if _, err := m.discover(id, "cli-project", false); err != nil {
					t.Fatal(err)
				}
			} else {
				id = createWeb(t, m, fmt.Sprintf("{\"name\":\"web-project\",\"cwd\":%q}", first))["id"]
				var ack handshakeAck
				var err error
				fc, ack, err = attachWorker(filepath.Join(m.workersDir, id+".sock"), id)
				if err != nil || !ack.OK {
					t.Fatalf("Web attach: %+v %v", ack, err)
				}
			}
			defer fc.close()

			h := m.handler()
			meta := func() map[string]any { return projectJSON(t, projectHTTP(t, h, id, "project", nil, 200)) }
			before := meta()
			if before["branch"] != "first" {
				t.Fatalf("starting project = %v", before)
			}
			if err := fc.writeFrame(ftInput, []byte("cd '"+next+"'\n")); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(3 * time.Second)
			for current := meta(); current["branch"] != "next"; current = meta() {
				if time.Now().After(deadline) {
					t.Fatalf("PTY cd did not change context: %v", current)
				}
				time.Sleep(15 * time.Millisecond)
			}
			stale := projectJSON(t, projectHTTP(t, h, id, "files", url.Values{"root": {before["projectKey"].(string)}}, 409))
			if stale["code"] != "project_changed" || stale["projectKey"] == before["projectKey"] {
				t.Fatalf("stale project = %v", stale)
			}
			if err := m.closeSession(id); err != nil {
				t.Fatal(err)
			}
			if ended := meta(); ended["projectKey"] != before["projectKey"] {
				t.Fatalf("ended project should use startup directory: %v", ended)
			}
		})
	}
}
