package main

import (
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func projectGitFixture(t *testing.T) (string, func(string, url.Values, int) map[string]any) {
	t.Helper()
	root, id := t.TempDir(), newID()
	testProjectGit(t, root, "init", "-b", "main")
	m := &manager{registry: map[string]regEntry{id: {Cwd: root}}}
	handler := m.handler()
	return root, func(route string, query url.Values, status int) map[string]any {
		t.Helper()
		return projectJSON(t, projectHTTP(t, handler, id, "git/"+route, query, status))
	}
}

func TestProjectGitWorkingTreeHTTP(t *testing.T) {
	root, request := projectGitFixture(t)
	write := func(name, content string) {
		t.Helper()
		writeLaunchFixture(t, filepath.Join(root, name), content, 0o600)
	}
	diff := func(path, scope string, status int) map[string]any {
		t.Helper()
		return request("diff", url.Values{"path": {path}, "scope": {scope}}, status)
	}

	if got := request("commits", nil, 200); got["emptyRepo"] != true || len(got["commits"].([]any)) != 0 {
		t.Fatalf("unborn commits = %v", got)
	}
	write("index.js", "base\n")
	testProjectGit(t, root, "add", "--", "index.js")
	write("index.js", "base\nunstaged\n")
	if got := diff("index.js", "all", 200); !strings.Contains(got["diff"].(string), "+unstaged") ||
		got["language"] != "javascript" || got["fileExists"] != true {
		t.Fatalf("unborn all omitted unstaged text: %v", got)
	}
	if got := diff("index.js", "staged", 200); strings.Contains(got["diff"].(string), "+unstaged") {
		t.Fatalf("unborn staged included unstaged text: %v", got)
	}

	old, renamed := "中文 old name.txt", "-[id].vue"
	write(old, strings.Repeat("preserve rename text\n", 12))
	write("large.txt", "before\n")
	write("replace.txt", "before\n")
	write("byte.bin", "\x00before")
	testProjectGit(t, root, "add", "--all")
	testProjectGit(t, root, "commit", "-m", "root", "-m", "first body")
	initial := testProjectGit(t, root, "rev-parse", "HEAD")
	testProjectGit(t, root, "mv", "--", old, renamed)
	write("index.js", "staged\n")
	testProjectGit(t, root, "add", "--", "index.js")
	write("index.js", "base\nunstaged\n")
	testProjectGit(t, root, "rm", "--", "replace.txt")
	write("replace.txt", "new untracked file\n")
	write("untracked.txt", "one\ntwo")
	write("empty.txt", "")
	write("more-lines.txt", strings.Repeat("\n", projectDiffLimit/2+10))
	write("large.txt", strings.Repeat("replacement line\n", 40_000))
	write("byte.bin", "\x00after")
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeLaunchFixture(t, outside, "outside content", 0o600)
	if err := os.Symlink(outside, filepath.Join(root, "outside-link")); err != nil {
		t.Fatal(err)
	}
	testProjectGit(t, root, "config", "diff.external", "/bin/false")

	status := request("status", nil, 200)
	rows := map[string]map[string]any{}
	for _, item := range status["changes"].([]any) {
		row := item.(map[string]any)
		rows[row["path"].(string)] = row
	}
	if rows[renamed]["oldPath"] != old || rows[renamed]["staged"] != "R" ||
		rows["index.js"]["stagedAdditions"] != float64(1) || rows["index.js"]["unstagedAdditions"] != float64(2) ||
		rows["untracked.txt"]["additions"] != float64(2) || rows["byte.bin"]["binary"] != true {
		t.Fatalf("status stitching = %v", rows)
	}
	if got := rows["replace.txt"]; got["staged"] != "D" || got["untracked"] != true ||
		!reflect.DeepEqual(got["scopes"], []any{"staged", "untracked"}) {
		t.Fatalf("removed and recreated path = %v", got)
	}
	if got := diff("index.js", "all", 200); got["emptyNetDiff"] != true || got["diff"] != "" {
		t.Fatalf("net-zero patch = %v", got)
	}
	rename := request("diff", url.Values{"path": {renamed}, "oldPath": {old}, "scope": {"staged"}}, 200)
	if rename["oldPath"] != old || !strings.Contains(rename["diff"].(string), "similarity index 100%") {
		t.Fatalf("rename patch = %v", rename)
	}
	request("diff", url.Values{"path": {renamed}, "oldPath": {"index.js"}, "scope": {"staged"}}, 400)
	if got := diff("replace.txt", "staged", 200); !strings.Contains(got["diff"].(string), "deleted file mode") {
		t.Fatalf("staged deletion patch = %v", got)
	}
	diff("outside-link", "untracked", 403)
	if got := diff("untracked.txt", "untracked", 200); !strings.Contains(got["diff"].(string), "@@ -0,0 +1,2 @@\n+one\n+two\n\\ No newline") {
		t.Fatalf("untracked patch = %v", got)
	}
	if got := diff("empty.txt", "untracked", 200); !strings.Contains(got["diff"].(string), "new file mode") || strings.Contains(got["diff"].(string), "@@") {
		t.Fatalf("empty file patch = %v", got)
	}
	for _, check := range []struct{ path, scope string }{{"large.txt", "unstaged"}, {"more-lines.txt", "untracked"}} {
		got := diff(check.path, check.scope, 200)
		if got["tooLarge"] != true || got["diff"] != "" || got["limitBytes"] != float64(projectDiffLimit) {
			t.Fatalf("bounded patch = %v", got)
		}
	}
	if got := diff("byte.bin", "unstaged", 200); got["binary"] != true || got["diff"] != "" {
		t.Fatalf("binary patch = %v", got)
	}
	commit := request("commit/"+initial[:9], nil, 200)
	if commit["hash"] != initial || commit["body"] != "first body\n" || commit["totalCount"] != float64(5) {
		t.Fatalf("root commit = %v", commit)
	}
	request("commit/--help", nil, 400)
	request("commit/0000000", nil, 404)
	request("diff", url.Values{"path": {"index.js"}, "commit": {"--help"}}, 400)
}

func TestProjectCommitsUnbornBranchHTTP(t *testing.T) {
	root, request := projectGitFixture(t)
	testProjectGit(t, root, "commit", "--allow-empty", "-m", "existing history")
	testProjectGit(t, root, "switch", "--orphan", "new-branch")
	if got := request("commits", nil, http.StatusOK); got["isGit"] != true ||
		got["emptyRepo"] != true || len(got["commits"].([]any)) != 0 {
		t.Fatalf("unborn branch with history on another branch = %v", got)
	}
}

func TestProjectGitDiffFileMetadataHTTP(t *testing.T) {
	root, request := projectGitFixture(t)
	name := filepath.Join(root, "demo.go")
	writeLaunchFixture(t, name, "package demo\n", 0o600)
	testProjectGit(t, root, "add", "--", "demo.go")
	testProjectGit(t, root, "commit", "-m", "add Go source")
	commit := testProjectGit(t, root, "rev-parse", "HEAD")
	inside := filepath.Join(root, "inside")
	outside := filepath.Join(t.TempDir(), "outside")
	writeLaunchFixture(t, inside, "inside\n", 0o600)
	writeLaunchFixture(t, outside, "outside\n", 0o600)

	for _, tc := range []struct {
		name   string
		create func() error
		exists bool
	}{
		{"regular", nil, true},
		{"deleted", nil, false},
		{"in-project absolute link", func() error { return os.Symlink(inside, name) }, true},
		{"outside link", func() error { return os.Symlink(outside, name) }, false},
		{"dangling link", func() error { return os.Symlink("missing", name) }, false},
		{"directory", func() error { return os.Mkdir(name, 0o700) }, false},
		{"FIFO", func() error { return syscall.Mkfifo(name, 0o600) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.create != nil {
				if err := tc.create(); err != nil {
					t.Fatal(err)
				}
			}
			got := request("diff", url.Values{"path": {"demo.go"}, "commit": {commit}}, http.StatusOK)
			if got["language"] != "go" || got["fileExists"] != tc.exists ||
				!strings.Contains(got["diff"].(string), "+package demo") {
				t.Fatalf("historical diff and working-tree metadata = %v", got)
			}
			if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		})
	}
}

func TestProjectGitMergeAndConflictHTTP(t *testing.T) {
	root, request := projectGitFixture(t)
	write := func(name, text string) { writeLaunchFixture(t, filepath.Join(root, name), text, 0o600) }
	write("shared.txt", "base\n")
	testProjectGit(t, root, "add", "--all")
	testProjectGit(t, root, "commit", "-m", "base")
	testProjectGit(t, root, "branch", "side")
	testProjectGit(t, root, "branch", "conflict")
	write("shared.txt", "main\n")
	testProjectGit(t, root, "commit", "-am", "main edit")
	historical := testProjectGit(t, root, "rev-parse", "HEAD")
	testProjectGit(t, root, "switch", "side")
	write("side.txt", "from second parent\n")
	testProjectGit(t, root, "add", "--all")
	testProjectGit(t, root, "commit", "-m", "side edit")
	testProjectGit(t, root, "switch", "main")
	testProjectGit(t, root, "merge", "--no-ff", "-m", "merge commit", "side")
	merge := testProjectGit(t, root, "rev-parse", "HEAD")
	list := request("commits", url.Values{"limit": {"1"}}, 200)["commits"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["hash"] != merge {
		t.Fatalf("recent commits = %v", list)
	}
	files := request("commit/"+merge, nil, 200)["files"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["path"] != "side.txt" {
		t.Fatalf("merge must compare to its first parent: %v", files)
	}
	diff := request("diff", url.Values{"path": {"side.txt"}, "commit": {merge}}, 200)
	if !strings.Contains(diff["diff"].(string), "+from second parent") {
		t.Fatalf("merge patch = %v", diff)
	}
	request("diff", url.Values{"path": {"shared.txt"}, "commit": {merge}}, 404)

	testProjectGit(t, root, "switch", "conflict")
	write("shared.txt", "from conflict branch\n")
	testProjectGit(t, root, "commit", "-am", "conflicting edit")
	testProjectGit(t, root, "switch", "main")
	mergeConflict := exec.CommandContext(t.Context(), "git", "-C", root, "merge", "conflict")
	mergeConflict.Env = append(os.Environ(), "GIT_COMMITTER_NAME=Limpet Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	if out, err := mergeConflict.CombinedOutput(); err == nil || !strings.Contains(string(out), "CONFLICT") {
		t.Fatalf("expected merge conflict: %s %v", out, err)
	}
	status := request("status", nil, 200)["changes"].([]any)
	if len(status) != 1 || status[0].(map[string]any)["conflicted"] != true ||
		len(status[0].(map[string]any)["scopes"].([]any)) != 0 {
		t.Fatalf("conflict row = %v", status)
	}
	diff = request("diff", url.Values{"path": {"shared.txt"}, "scope": {"unstaged"}}, 200)
	if diff["conflicted"] != true || diff["diff"] != "" {
		t.Fatalf("combined conflict patch exposed: %v", diff)
	}
	diff = request("diff", url.Values{"path": {"shared.txt"}, "commit": {historical}}, 200)
	if diff["conflicted"] != false || !strings.Contains(diff["diff"].(string), "+main") {
		t.Fatalf("working-tree conflict hid the historical patch: %v", diff)
	}
}

func TestProjectGitPatchLimitKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "child.pid")
	t.Setenv("LIMPET_PATCH_TEST_PID", pidPath)
	// A producer and its background child both retain the output pipe until the process group is stopped.
	writeLaunchFixture(t, filepath.Join(dir, "git"), `#!/bin/sh
sleep 30 &
printf '%s\n' "$!" > "$LIMPET_PATCH_TEST_PID"
head -c 524289 /dev/zero
wait
`, 0o700)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	p := projectContext{root: dir}
	patch, large, err := p.gitPatch(t.Context(), []string{"diff", "-p"})
	if err != nil || !large || len(patch) != 0 {
		t.Fatalf("oversized producer = %d bytes large=%t err=%v", len(patch), large, err)
	}
	pid, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	stat, err := os.ReadFile("/proc/" + strings.TrimSpace(string(pid)) + "/stat")
	if err == nil {
		end := strings.LastIndexByte(string(stat), ')')
		if end < 0 || strings.Fields(string(stat[end+1:]))[0] != "Z" {
			t.Fatalf("descendant still live: %s", stat)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestProjectGitOutsideRepositoryHTTP(t *testing.T) {
	id := newID()
	m := &manager{registry: map[string]regEntry{id: {Cwd: t.TempDir()}}}
	for route, key := range map[string]string{"status": "changes", "commits": "commits"} {
		meta := projectJSON(t, projectHTTP(t, m.handler(), id, "git/"+route, nil, http.StatusOK))
		if meta["isGit"] != false || len(meta[key].([]any)) != 0 {
			t.Fatalf("non-Git %s = %v", route, meta)
		}
	}
}
