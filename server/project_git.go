package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	projectGitTimeout          = 5 * time.Second
	projectChangesLimit        = 500
	projectDiffLimit           = 512 << 10
	projectUntrackedStatsLimit = 256 << 10
	gitEmptyTree               = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
)

var projectCommitHash = regexp.MustCompile(`^[0-9a-fA-F]{4,40}$`)

type projectGitCounts struct {
	Additions int  `json:"additions"`
	Deletions int  `json:"deletions"`
	Binary    bool `json:"binary"`
}

type projectGitPath struct {
	Path    string `json:"path"`
	OldPath string `json:"oldPath"`
	Status  string `json:"status"`
	projectGitCounts
}

type projectGitChange struct {
	Path              string   `json:"path"`
	OldPath           string   `json:"oldPath"`
	Staged            string   `json:"staged"`
	Unstaged          string   `json:"unstaged"`
	Untracked         bool     `json:"untracked"`
	Conflicted        bool     `json:"conflicted"`
	Scopes            []string `json:"scopes"`
	StagedAdditions   int      `json:"stagedAdditions"`
	StagedDeletions   int      `json:"stagedDeletions"`
	UnstagedAdditions int      `json:"unstagedAdditions"`
	UnstagedDeletions int      `json:"unstagedDeletions"`
	projectGitCounts
}

func (p projectContext) git(ctx context.Context, args ...string) ([]byte, error) {
	return projectGitOutput(ctx, p.root, projectGitTimeout, args...)
}

func gitNULFields(out []byte) []string {
	if len(out) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

func renameState(code byte) bool {
	return code == 'R' || code == 'C'
}

func parseProjectStatus(out []byte) ([]projectGitChange, error) {
	fields := gitNULFields(out)
	rows := make([]projectGitChange, 0, len(fields))
	indices := make(map[string]int, len(fields))
	for len(fields) != 0 {
		field := fields[0]
		fields = fields[1:]
		if len(field) < 4 || field[2] != ' ' {
			return nil, fmt.Errorf("Git porcelain 状态行无效: %q", field)
		}
		x, y, path := field[0], field[1], field[3:]
		i, exists := indices[path]
		if !exists {
			i = len(rows)
			indices[path] = i
			rows = append(rows, projectGitChange{Path: path, Staged: " ", Unstaged: " ", Scopes: []string{}})
		}
		row := &rows[i]
		if x == '?' && y == '?' {
			row.Untracked = true
			if !exists {
				row.Staged, row.Unstaged = "?", "?"
			}
			continue
		}
		row.Staged, row.Unstaged = string(x), string(y)
		if renameState(x) || renameState(y) {
			if len(fields) == 0 || fields[0] == "" {
				return nil, errors.New("Git porcelain 重命名缺少旧路径")
			}
			row.OldPath, fields = fields[0], fields[1:]
		}
		switch field[:2] {
		case "DD", "AU", "UD", "UA", "DU", "AA", "UU":
			row.Conflicted = true
		}
	}
	for i := range rows {
		row := &rows[i]
		if row.Conflicted {
			continue
		}
		if row.Staged != " " && row.Staged != "?" {
			row.Scopes = append(row.Scopes, "staged")
		}
		if row.Unstaged != " " && row.Unstaged != "?" {
			row.Scopes = append(row.Scopes, "unstaged")
		}
		if row.Untracked {
			row.Scopes = append(row.Scopes, "untracked")
		}
	}
	return rows, nil
}

func parseProjectNumstat(out []byte) (map[string]projectGitCounts, error) {
	fields := gitNULFields(out)
	stats := make(map[string]projectGitCounts, len(fields))
	for len(fields) != 0 {
		record := strings.SplitN(fields[0], "\t", 3)
		fields = fields[1:]
		if len(record) != 3 {
			return nil, errors.New("Git numstat 状态行字段不足")
		}
		path := record[2]
		if path == "" {
			if len(fields) < 2 || fields[0] == "" || fields[1] == "" {
				return nil, errors.New("Git numstat 重命名缺少路径")
			}
			path, fields = fields[1], fields[2:]
		}
		if record[0] == "-" && record[1] == "-" {
			stats[path] = projectGitCounts{Binary: true}
			continue
		}
		add, addErr := strconv.Atoi(record[0])
		del, delErr := strconv.Atoi(record[1])
		if addErr != nil || delErr != nil || add < 0 || del < 0 {
			return nil, fmt.Errorf("Git numstat 无效行数: %q %q", record[0], record[1])
		}
		stats[path] = projectGitCounts{Additions: add, Deletions: del}
	}
	return stats, nil
}

func parseProjectNameStatus(out []byte) ([]projectGitPath, error) {
	fields := gitNULFields(out)
	files := make([]projectGitPath, 0, len(fields)/2)
	for len(fields) != 0 {
		if len(fields) < 2 || fields[0] == "" || fields[1] == "" {
			return nil, errors.New("Git name-status 状态行字段不足")
		}
		file := projectGitPath{Status: fields[0][:1], Path: fields[1]}
		fields = fields[2:]
		if renameState(file.Status[0]) {
			if len(fields) == 0 || fields[0] == "" {
				return nil, errors.New("Git name-status 重命名缺少新路径")
			}
			file.OldPath, file.Path, fields = file.Path, fields[0], fields[1:]
		}
		files = append(files, file)
	}
	return files, nil
}

func (p projectContext) gitStatus(ctx context.Context, paths ...string) ([]projectGitChange, error) {
	args := []string{"status", "--porcelain=v1", "-z", "-uall", "--renames", "--"}
	out, err := p.git(ctx, append(args, paths...)...)
	if err != nil {
		return nil, err
	}
	return parseProjectStatus(out)
}

func (p projectContext) gitStats(ctx context.Context, options ...string) (map[string]projectGitCounts, error) {
	args := append([]string{"diff", "-M", "--numstat", "-z"}, options...)
	out, err := p.git(ctx, args...)
	if err != nil {
		return nil, err
	}
	return parseProjectNumstat(out)
}

func (p projectContext) untrackedStats(root *os.Root, name string) (projectGitCounts, error) {
	file, info, err := p.openRegular(root, name)
	if err != nil {
		var e projectError
		if errors.As(err, &e) && (e.status == http.StatusNotFound || e.status == http.StatusBadRequest || errors.Is(err, errProjectOutside)) {
			// Git still lists a symlink or an entry that disappeared. There is no in-project file to count.
			return projectGitCounts{}, nil
		}
		return projectGitCounts{}, err
	}
	defer file.Close()
	if info.Size() > projectUntrackedStatsLimit {
		return projectGitCounts{}, nil
	}
	data, err := io.ReadAll(io.LimitReader(file, projectUntrackedStatsLimit+1))
	if err != nil {
		return projectGitCounts{}, err
	}
	if len(data) > projectUntrackedStatsLimit {
		return projectGitCounts{}, nil
	}
	if projectBinary(data, http.DetectContentType(data)) {
		return projectGitCounts{Binary: true}, nil
	}
	return projectGitCounts{Additions: projectLineCount(data)}, nil
}

func (m *manager) handleProjectGitStatus(w http.ResponseWriter, r *http.Request) {
	p, ok := m.projectRequest(w, r)
	if !ok {
		return
	}
	result := struct {
		ProjectKey string             `json:"projectKey"`
		IsGit      bool               `json:"isGit"`
		Truncated  bool               `json:"truncated"`
		TotalCount int                `json:"totalCount"`
		Changes    []projectGitChange `json:"changes"`
		projectHead
	}{ProjectKey: p.key, IsGit: p.isGit, Changes: []projectGitChange{}}
	if !p.isGit {
		writeJSON(w, http.StatusOK, result)
		return
	}
	ctx := r.Context()
	head, err := p.gitHead(ctx)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	result.projectHead = head
	changes, err := p.gitStatus(ctx)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	result.TotalCount = len(changes)
	result.Truncated = len(changes) > projectChangesLimit
	result.Changes = changes[:min(len(changes), projectChangesLimit)]
	if len(result.Changes) != 0 {
		var needStaged, needUnstaged bool
		for _, row := range result.Changes {
			needStaged = needStaged || slices.Contains(row.Scopes, "staged")
			needUnstaged = needUnstaged || slices.Contains(row.Scopes, "unstaged")
		}
		var staged, unstaged map[string]projectGitCounts
		var stagedErr, unstagedErr error
		var stats sync.WaitGroup
		if needStaged {
			stats.Go(func() { staged, stagedErr = p.gitStats(ctx, "--cached") })
		}
		if needUnstaged {
			stats.Go(func() { unstaged, unstagedErr = p.gitStats(ctx) })
		}
		stats.Wait()
		if err := errors.Join(stagedErr, unstagedErr); err != nil {
			writeProjectError(w, err)
			return
		}
		root, err := os.OpenRoot(p.root)
		if err != nil {
			writeProjectError(w, projectDiskError(err))
			return
		}
		defer root.Close()
		for i := range result.Changes {
			if ctx.Err() != nil {
				return
			}
			row := &result.Changes[i]
			if row.Conflicted {
				continue
			}
			index, tree := staged[row.Path], unstaged[row.Path]
			if row.Untracked {
				counts, err := p.untrackedStats(root, row.Path)
				if err != nil {
					writeProjectError(w, fmt.Errorf("统计未跟踪文件 %q: %w", row.Path, err))
					return
				}
				tree.Additions += counts.Additions
				tree.Binary = tree.Binary || counts.Binary
			}
			row.StagedAdditions, row.StagedDeletions = index.Additions, index.Deletions
			row.UnstagedAdditions, row.UnstagedDeletions = tree.Additions, tree.Deletions
			row.projectGitCounts = projectGitCounts{
				Additions: index.Additions + tree.Additions, Deletions: index.Deletions + tree.Deletions,
				Binary: index.Binary || tree.Binary,
			}
		}
	}
	writeJSON(w, http.StatusOK, result)
}

type projectGitCommit struct {
	Hash        string `json:"hash"`
	ShortHash   string `json:"shortHash"`
	Subject     string `json:"subject"`
	Author      string `json:"author"`
	CommittedAt string `json:"committedAt"`
}

const projectCommitFormat = "--format=%H%x00%h%x00%s%x00%an%x00%cI"

func commitFields(fields []string) projectGitCommit {
	return projectGitCommit{fields[0], fields[1], fields[2], fields[3], fields[4]}
}

func (m *manager) handleProjectCommits(w http.ResponseWriter, r *http.Request) {
	p, ok := m.projectRequest(w, r)
	if !ok {
		return
	}
	result := struct {
		ProjectKey string             `json:"projectKey"`
		IsGit      bool               `json:"isGit"`
		EmptyRepo  bool               `json:"emptyRepo"`
		Commits    []projectGitCommit `json:"commits"`
	}{ProjectKey: p.key, IsGit: p.isGit, Commits: []projectGitCommit{}}
	if p.isGit {
		limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
		if err != nil {
			limit = 20
		}
		out, err := p.git(r.Context(), "log", "--no-show-signature", "-z", "-n", strconv.Itoa(min(50, max(1, limit))), projectCommitFormat)
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || !strings.Contains(string(exit.Stderr), "does not have any commits yet") {
				writeProjectError(w, err)
				return
			}
			result.EmptyRepo = true
		}
		fields := gitNULFields(out)
		if len(fields)%5 != 0 {
			writeProjectError(w, errors.New("Git 提交列表输出字段不完整"))
			return
		}
		for len(fields) > 0 {
			result.Commits = append(result.Commits, commitFields(fields[:5]))
			fields = fields[5:]
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func (p projectContext) resolveCommit(ctx context.Context, hash string) (string, error) {
	if !projectCommitHash.MatchString(hash) {
		return "", projectError{http.StatusBadRequest, errors.New("提交 hash 必须为 4–40 位十六进制")}
	}
	if !p.isGit {
		return "", projectError{http.StatusNotFound, errors.New("当前目录不是 Git 仓库")}
	}
	out, err := p.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", hash+"^{commit}")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", projectError{http.StatusNotFound, errors.New("提交不存在或 hash 不唯一")}
	}
	return gitLine(out), err
}

func projectCommitTreeArgs() []string {
	return []string{"diff-tree", "--root", "--diff-merges=first-parent", "--no-commit-id", "-r", "-M"}
}

func (m *manager) handleProjectCommit(w http.ResponseWriter, r *http.Request) {
	p, ok := m.projectRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	hash, err := p.resolveCommit(ctx, r.PathValue("hash"))
	if err != nil {
		writeProjectError(w, err)
		return
	}
	out, err := p.git(ctx, "log", "--no-show-signature", "-z", "-1", projectCommitFormat+"%x00%b", hash)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	meta := gitNULFields(out)
	if len(meta) != 6 {
		writeProjectError(w, errors.New("Git 提交信息字段不完整"))
		return
	}
	names, err := p.git(ctx, append(projectCommitTreeArgs(), "--name-status", "-z", hash)...)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	files, err := parseProjectNameStatus(names)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	out, err = p.git(ctx, append(projectCommitTreeArgs(), "--numstat", "-z", hash)...)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	counts, err := parseProjectNumstat(out)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	total := len(files)
	files = files[:min(total, projectChangesLimit)]
	for i := range files {
		files[i].projectGitCounts = counts[files[i].Path]
	}
	writeJSON(w, http.StatusOK, struct {
		ProjectKey string           `json:"projectKey"`
		Body       string           `json:"body"`
		Truncated  bool             `json:"truncated"`
		TotalCount int              `json:"totalCount"`
		Files      []projectGitPath `json:"files"`
		projectGitCommit
	}{p.key, meta[5], len(files) < total, total, files, commitFields(meta[:5])})
}

type projectGitDiff struct {
	ProjectKey   string `json:"projectKey"`
	Path         string `json:"path"`
	OldPath      string `json:"oldPath"`
	Scope        string `json:"scope"`
	Commit       string `json:"commit"`
	Binary       bool   `json:"binary"`
	Conflicted   bool   `json:"conflicted"`
	TooLarge     bool   `json:"tooLarge"`
	LimitBytes   int    `json:"limitBytes"`
	EmptyNetDiff bool   `json:"emptyNetDiff"`
	Language     string `json:"language"`
	FileExists   bool   `json:"fileExists"`
	Diff         string `json:"diff"`
}

func (m *manager) handleProjectDiff(w http.ResponseWriter, r *http.Request) {
	p, ok := m.projectRequest(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	name, err := cleanProjectPath(query.Get("path"), false)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	old := query.Get("oldPath")
	if old != "" {
		old, err = cleanProjectPath(old, false)
		if err != nil {
			writeProjectError(w, err)
			return
		}
	}
	ctx := r.Context()
	diff, err := p.fileDiff(ctx, name, old, query.Get("scope"), query.Get("commit"))
	if err != nil {
		if ctx.Err() == nil {
			writeProjectError(w, err)
		}
		return
	}
	diff.Language = projectFileLanguage(name)
	root, err := os.OpenRoot(p.root)
	if err != nil {
		writeProjectError(w, projectDiskError(err))
		return
	}
	defer root.Close()
	if relative, err := p.diskRelative(filepath.Join(p.root, name)); err == nil {
		if info, err := root.Stat(relative); err == nil {
			diff.FileExists = info.Mode().IsRegular()
		}
	}
	writeJSON(w, http.StatusOK, diff)
}

func (p projectContext) fileDiff(ctx context.Context, name, requestedOld, scope, commit string) (projectGitDiff, error) {
	result := projectGitDiff{ProjectKey: p.key, Path: name, LimitBytes: projectDiffLimit}
	literal := ":(literal)" + name
	var base []string
	var status projectGitChange
	if commit != "" {
		hash, err := p.resolveCommit(ctx, commit)
		if err != nil {
			return result, err
		}
		result.Commit = hash
		base = append(projectCommitTreeArgs(), hash)
	} else {
		if !p.isGit {
			return result, projectError{http.StatusNotFound, errors.New("当前目录不是 Git 仓库")}
		}
		if scope == "" {
			scope = "all"
		}
		switch scope {
		case "all", "staged", "unstaged", "untracked":
		default:
			return result, projectError{http.StatusBadRequest, errors.New("无效的 diff 范围")}
		}
		result.Scope = scope
		rows, err := p.gitStatus(ctx, literal)
		if err != nil {
			return result, err
		}
		if i := slices.IndexFunc(rows, func(change projectGitChange) bool { return change.Path == name }); i >= 0 {
			status = rows[i]
		}
		if status.Conflicted {
			result.Conflicted = true
			return result, nil
		}
		if scope == "untracked" || (scope == "all" && slices.Equal(status.Scopes, []string{"untracked"})) {
			if !status.Untracked || requestedOld != "" {
				return result, projectError{http.StatusBadRequest, errors.New("路径不是对应的未跟踪文件")}
			}
			result.Diff, result.Binary, result.TooLarge, err = p.untrackedPatch(name)
			return result, err
		}
		base = []string{"diff", "-M"}
		switch scope {
		case "staged":
			base = append(base, "--cached")
		case "all":
			head, err := p.gitHead(ctx)
			if err != nil {
				return result, err
			}
			if head.EmptyRepo {
				base = append(base, gitEmptyTree)
			} else {
				base = append(base, "HEAD")
			}
		}
	}

	// 先按完整比较范围识别 rename，再把通过配对核对的路径交给 patch 命令。
	catalog, err := p.git(ctx, append(slices.Clone(base), "--name-status", "-z", "--")...)
	if err != nil {
		return result, err
	}
	changes, err := parseProjectNameStatus(catalog)
	if err != nil {
		return result, err
	}
	i := slices.IndexFunc(changes, func(change projectGitPath) bool { return change.Path == name })
	if i < 0 {
		if requestedOld == "" && result.Scope == "all" && len(status.Scopes) > 0 {
			result.EmptyNetDiff = true
			return result, nil
		}
		return result, projectError{http.StatusNotFound, errors.New("指定范围内没有该文件变更")}
	}
	change := changes[i]
	if requestedOld != "" && change.OldPath != requestedOld {
		return result, projectError{http.StatusBadRequest, errors.New("旧路径与指定范围内的重命名不匹配")}
	}
	result.OldPath = change.OldPath
	args := append(base, "-p", "--unified=3")
	args = append(args, "--", literal)
	if change.OldPath != "" {
		args = append(args, ":(literal)"+change.OldPath)
	}
	patch, tooLarge, err := p.gitPatch(ctx, args)
	if err != nil {
		return result, err
	}
	result.TooLarge = tooLarge
	if !tooLarge {
		// 工作树可在两次 Git 调用之间变化，禁止把拆开的两个 patch 当成同一文件。
		files := 0
		for line := range bytes.SplitSeq(patch, []byte{'\n'}) {
			switch {
			case bytes.HasPrefix(line, []byte("diff --git ")):
				files++
			case bytes.HasPrefix(line, []byte("Binary files ")) && bytes.HasSuffix(line, []byte(" differ")),
				bytes.Equal(line, []byte("GIT binary patch")):
				result.Binary = true
			}
		}
		if files > 1 {
			return result, projectError{http.StatusConflict, errors.New("文件变更已更新，请刷新变更列表")}
		}
		if !result.Binary {
			result.Diff = string(patch)
		}
		result.EmptyNetDiff = result.Scope == "all" && len(patch) == 0
	}
	return result, nil
}

func (p projectContext) gitPatch(ctx context.Context, args []string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, projectGitTimeout)
	defer cancel()
	cmd := projectGitCommand(ctx, p.root, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	patch, readErr := io.ReadAll(io.LimitReader(stdout, projectDiffLimit+1))
	tooLarge := len(patch) > projectDiffLimit
	if tooLarge || readErr != nil {
		_ = cmd.Cancel()
		_ = stdout.Close()
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if tooLarge {
		return nil, true, nil
	}
	if readErr != nil {
		return nil, false, readErr
	}
	if waitErr != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			waitErr = fmt.Errorf("%s: %w", detail, waitErr)
		}
		return nil, false, waitErr
	}
	return patch, false, nil
}

func patchPath(name string) string {
	if !strings.ContainsAny(name, " \t\n\r\"\\") && strings.IndexFunc(name, func(r rune) bool { return r < 32 || r == 127 }) < 0 {
		return name
	}
	var out strings.Builder
	out.WriteByte('"')
	for i := range len(name) {
		c := name[i]
		switch c {
		case '\\', '"':
			out.WriteByte('\\')
			out.WriteByte(c)
		case '\t':
			out.WriteString("\\t")
		case '\n':
			out.WriteString("\\n")
		case '\r':
			out.WriteString("\\r")
		default:
			if c < 32 || c == 127 {
				fmt.Fprintf(&out, "\\%03o", c)
			} else {
				out.WriteByte(c)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

func (p projectContext) untrackedPatch(name string) (patch string, binary, tooLarge bool, err error) {
	root, err := os.OpenRoot(p.root)
	if err != nil {
		return "", false, false, projectDiskError(err)
	}
	defer root.Close()
	file, info, err := p.openRegular(root, name)
	if err != nil {
		return "", false, false, err
	}
	defer file.Close()
	if info.Size() > projectDiffLimit {
		return "", false, true, nil
	}
	data, err := io.ReadAll(io.LimitReader(file, projectDiffLimit+1))
	if err != nil {
		return "", false, false, projectDiskError(err)
	}
	if len(data) > projectDiffLimit {
		return "", false, true, nil
	}
	if projectBinary(data, http.DetectContentType(data)) {
		return "", true, false, nil
	}

	var diff strings.Builder
	mode := "100644"
	if info.Mode()&0o100 != 0 {
		mode = "100755"
	}
	dst := patchPath("b/" + name)
	fmt.Fprintf(&diff, "diff --git %s %s\nnew file mode %s\n", patchPath("a/"+name), dst, mode)
	if len(data) > 0 {
		fmt.Fprintf(&diff, "--- /dev/null\n+++ %s\n@@ -0,0 +1,%d @@\n", dst, projectLineCount(data))
		for len(data) > 0 {
			line, rest, newline := bytes.Cut(data, []byte{'\n'})
			diff.WriteByte('+')
			diff.Write(line)
			diff.WriteByte('\n')
			if !newline {
				diff.WriteString("\\ No newline at end of file\n")
			}
			if diff.Len() > projectDiffLimit {
				return "", false, true, nil
			}
			data = rest
		}
	}
	if diff.Len() > projectDiffLimit {
		return "", false, true, nil
	}
	return diff.String(), false, false, nil
}
