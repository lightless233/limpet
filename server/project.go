package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type projectContext struct {
	root, cwd, key, initialDir string
	isGit                      bool
}

type projectError struct {
	status int
	err    error
}

func (e projectError) Error() string { return e.err.Error() }
func (e projectError) Unwrap() error { return e.err }

func writeProjectError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	var requestErr projectError
	switch {
	case errors.As(err, &requestErr):
		status = requestErr.status
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func (m *manager) projectRequest(w http.ResponseWriter, r *http.Request) (projectContext, bool) {
	// ServeMux 的 GET 模式也匹配 HEAD，项目接口只接受 GET。
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "接口仅支持 GET"})
		return projectContext{}, false
	}
	p, err := m.sessionProject(r.Context(), r.PathValue("id"))
	if err != nil {
		if r.Context().Err() == nil {
			writeProjectError(w, err)
		}
		return p, false
	}
	if key := r.URL.Query().Get("root"); key != "" && key != p.key {
		writeJSON(w, http.StatusConflict, map[string]string{
			"code": "project_changed", "error": "项目目录已切换", "projectKey": p.key,
		})
		return p, false
	}
	return p, true
}

func (m *manager) sessionProject(ctx context.Context, id string) (projectContext, error) {
	m.mu.Lock()
	reg, registered := m.registry[id]
	h := m.sessions[id]
	var pid int
	if h != nil && reg.EndedAt == nil {
		pid = h.pid
	}
	m.mu.Unlock()
	if h == nil && !registered {
		return projectContext{}, projectError{http.StatusNotFound, errNotFound}
	}

	dir := reg.Cwd
	if pid > 0 {
		if cwd := ptyWorkingDir(ctx, pid); cwd != "" {
			dir = cwd
		}
	}
	if err := ctx.Err(); err != nil {
		return projectContext{}, err
	}
	var realDir string
	var err error
	if filepath.IsAbs(dir) {
		realDir, err = filepath.EvalSymlinks(dir)
		if err == nil {
			var d *os.File
			d, err = os.OpenFile(realDir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
			if err == nil {
				_ = d.Close()
			}
		}
	}
	if realDir == "" || err != nil {
		msg := errors.New("会话工作目录不存在或不可访问")
		if err != nil {
			msg = fmt.Errorf("%w: %v", msg, err)
		}
		return projectContext{}, projectError{http.StatusNotFound, msg}
	}

	p := projectContext{root: realDir, cwd: realDir}
	output, err := projectGitOutput(ctx, realDir, 3*time.Second, "rev-parse", "--show-toplevel")
	switch {
	case err == nil:
		root, evalErr := filepath.EvalSymlinks(gitLine(output))
		if evalErr != nil {
			return p, fmt.Errorf("解析 Git 项目根目录: %w", evalErr)
		}
		rel, inside := projectRelative(root, realDir)
		if !filepath.IsAbs(root) || !inside {
			return p, fmt.Errorf("会话目录 %q 不在 Git 项目根 %q 内", realDir, root)
		}
		p.root, p.initialDir, p.isGit = root, rel, true
	case errors.Is(err, exec.ErrNotFound):
	case gitOutsideRepository(err) && noGitMarker(realDir):
	default:
		return p, fmt.Errorf("探测 Git 项目根目录: %w", err)
	}
	hash := sha256.Sum256([]byte(p.root))
	p.key = fmt.Sprintf("%x", hash[:8])
	return p, nil
}

func gitOutsideRepository(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) &&
		strings.Contains(string(exit.Stderr), "not a git repository (or any of the parent directories): .git")
}

func noGitMarker(dir string) bool {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return true
		}
		dir = parent
	}
}

func gitLine(out []byte) string {
	return strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r")
}

func projectRelative(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	if rel == "." {
		rel = ""
	}
	return filepath.ToSlash(rel), true
}

func projectGitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	flags := []string{"--no-pager", "-C", dir, "-c", "core.fsmonitor=false", "-c", "core.quotepath=false", args[0]}
	if args[0] == "diff" || args[0] == "diff-tree" {
		flags = append(flags, "--no-ext-diff", "--no-textconv", "--no-color")
	}
	cmd := exec.CommandContext(ctx, "git", append(flags, args[1:]...)...)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_PREFIX",
			"GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C.UTF-8")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 250 * time.Millisecond
	return cmd
}

func projectGitOutput(ctx context.Context, dir string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := projectGitCommand(ctx, dir, args...).Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return nil, fmt.Errorf("%s: %w", strings.TrimSpace(string(exit.Stderr)), err)
	}
	return out, err
}

type projectHead struct {
	Branch    string `json:"branch"`
	Head      string `json:"head"`
	Detached  bool   `json:"detached"`
	EmptyRepo bool   `json:"emptyRepo"`
}

func (p projectContext) gitHead(ctx context.Context) (projectHead, error) {
	if !p.isGit {
		return projectHead{}, nil
	}
	const timeout = 5 * time.Second
	branch, err := projectGitOutput(ctx, p.root, timeout, "symbolic-ref", "--quiet", "--short", "HEAD")
	var exit *exec.ExitError
	detached := errors.As(err, &exit) && exit.ExitCode() == 1
	if err != nil && !detached {
		return projectHead{}, err
	}
	result := projectHead{Branch: gitLine(branch), Detached: detached}
	head, err := projectGitOutput(ctx, p.root, timeout, "rev-parse", "--verify", "--quiet", "--short", "HEAD")
	if err == nil {
		result.Head = gitLine(head)
	} else if !detached && errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 {
		result.EmptyRepo = true
	} else {
		return result, err
	}
	return result, nil
}

func (m *manager) handleProject(w http.ResponseWriter, r *http.Request) {
	p, ok := m.projectRequest(w, r)
	if !ok {
		return
	}
	head, err := p.gitHead(r.Context())
	if err != nil {
		writeProjectError(w, fmt.Errorf("读取 Git HEAD: %w", err))
		return
	}
	home, _ := os.UserHomeDir()
	writeJSON(w, http.StatusOK, struct {
		SessionID   string `json:"sessionId"`
		ProjectKey  string `json:"projectKey"`
		IsGit       bool   `json:"isGit"`
		RootName    string `json:"rootName"`
		RootDisplay string `json:"rootDisplay"`
		CwdDisplay  string `json:"cwdDisplay"`
		InitialDir  string `json:"initialDir"`
		projectHead
	}{
		SessionID: r.PathValue("id"), ProjectKey: p.key, IsGit: p.isGit,
		RootName: filepath.Base(p.root), RootDisplay: displayCwd(p.root, home),
		CwdDisplay: displayCwd(p.cwd, home), InitialDir: p.initialDir, projectHead: head,
	})
}

func ptyWorkingDir(ctx context.Context, workerPID int) string {
	proc := "/proc/" + strconv.Itoa(workerPID)
	tasks, err := os.ReadDir(proc + "/task")
	var children []string
	complete := err == nil
	for _, task := range tasks {
		data, err := os.ReadFile(proc + "/task/" + task.Name() + "/children")
		if err != nil {
			complete = false
		} else {
			children = append(children, strings.Fields(string(data))...)
		}
	}
	pid, start := findPTYRoot(ctx, children, workerPID)
	if !complete || pid == "" {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return ""
		}
		children = children[:0]
		for _, entry := range entries {
			if entry.IsDir() {
				children = append(children, entry.Name())
			}
		}
		pid, start = findPTYRoot(ctx, children, workerPID)
	}
	if pid == "" {
		return ""
	}
	cwd, err := os.Readlink("/proc/" + pid + "/cwd")
	if err != nil || !filepath.IsAbs(cwd) || strings.HasSuffix(cwd, " (deleted)") {
		return ""
	}
	if current := ptyRootStart(pid, workerPID); current != start {
		return ""
	}
	if info, err := os.Stat(cwd); err == nil && info.IsDir() {
		return cwd
	}
	return ""
}

func findPTYRoot(ctx context.Context, children []string, workerPID int) (string, uint64) {
	var first string
	var earliest uint64
	for _, pid := range children {
		if ctx.Err() != nil {
			return "", 0
		}
		if start := ptyRootStart(pid, workerPID); start != 0 && (earliest == 0 || start < earliest) {
			first, earliest = pid, start
		}
	}
	return first, earliest
}

func ptyRootStart(pid string, workerPID int) uint64 {
	if n, err := strconv.Atoi(pid); err != nil || n <= 0 {
		return 0
	}
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return 0
	}
	// comm 可包含空格与括号，字段从最后一个右括号后开始。
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return 0
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[1] != strconv.Itoa(workerPID) ||
		fields[3] != pid || fields[4] == "0" {
		return 0
	}
	start, _ := strconv.ParseUint(fields[19], 10, 64)
	return start
}
