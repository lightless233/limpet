package main

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// writeJSON 统一的 JSON 响应。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// nameValid 会话名（显示名）校验。规则沿用 001：非空、≤100 字符（UTF-8 计）、
// 禁 `:` `.` 与控制字符——tmux 的技术限制已消失，规则作为产品选择保留（spec 003）。
func nameValid(name string) bool {
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return false
	}
	if strings.ContainsAny(name, ":.") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// readBody 读取请求体（上限 4KiB，名称场景绰绰有余）。
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	const maxBody = 4096
	return io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
}

var errHome = errors.New("无法获取用户主目录")

func workspaceDir(cwd string) (string, error) {
	if strings.ContainsRune(cwd, 0) {
		return "", errors.New("工作目录不能包含 NUL")
	}
	if strings.TrimSpace(cwd) == "" || cwd == "~" || strings.HasPrefix(cwd, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errHome
		}
		if suffix, ok := strings.CutPrefix(cwd, "~/"); ok {
			cwd = filepath.Join(home, suffix)
		} else {
			cwd = home
		}
	}
	if !filepath.IsAbs(cwd) {
		return "", errors.New("工作目录必须是绝对路径")
	}
	cwd = filepath.Clean(cwd)
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return "", errors.New("工作目录不存在、不可访问或不是目录")
	}
	return cwd, nil
}

type dirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type dirListing struct {
	Path   string     `json:"path"`
	Parent string     `json:"parent"`
	Dirs   []dirEntry `json:"dirs"`
}

// handleListDirs GET /api/dirs。只读列出指定目录下的子目录与目录符号链接，供新建会话浏览路径。
func (m *manager) handleListDirs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dir, err := workspaceDir(q.Get("path"))
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errHome) {
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	hiddenParam := q.Get("hidden")
	showHidden := hiddenParam == "1" || hiddenParam == "true"

	entries, err := os.ReadDir(dir)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, os.ErrPermission) {
			status = http.StatusForbidden
		}
		writeJSON(w, status, map[string]string{"error": "读取目录失败：" + err.Error()})
		return
	}

	home, _ := os.UserHomeDir()
	dirs := make([]dirEntry, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		isDir := entry.IsDir()
		if !isDir && entry.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(fullPath)
			isDir = err == nil && info.IsDir()
		}
		if !isDir {
			continue
		}
		dirs = append(dirs, dirEntry{
			Name: name,
			Path: displayCwd(fullPath, home),
		})
	}
	slices.SortFunc(dirs, func(a, b dirEntry) int {
		if d := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); d != 0 {
			return d
		}
		return strings.Compare(a.Name, b.Name)
	})

	parent := ""
	if p := filepath.Dir(dir); p != dir {
		parent = displayCwd(p, home)
	}
	writeJSON(w, http.StatusOK, dirListing{
		Path:   displayCwd(dir, home),
		Parent: parent,
		Dirs:   dirs,
	})
}

func dirNameValid(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// handleCreateDir POST /api/dirs。在已校验存在的父目录下创建单级子文件夹。
func (m *manager) handleCreateDir(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Parent string `json:"parent"`
		Name   string `json:"name"`
	}
	b, err := readBody(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "读取请求体失败"})
		return
	}
	if err := json.Unmarshal(b, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	parent, err := workspaceDir(body.Parent)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errHome) {
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	name := strings.TrimSpace(body.Name)
	if !dirNameValid(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "文件夹名称不合法"})
		return
	}
	createdPath := filepath.Join(parent, name)
	if err := os.Mkdir(createdPath, 0o755); err != nil {
		switch {
		case errors.Is(err, os.ErrExist):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "同名文件或目录已存在"})
		case errors.Is(err, os.ErrPermission):
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "没有权限在此目录创建文件夹"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "创建文件夹失败：" + err.Error()})
		}
		return
	}
	home, _ := os.UserHomeDir()
	writeJSON(w, http.StatusOK, dirEntry{
		Name: name,
		Path: displayCwd(createdPath, home),
	})
}

func errorStatus(err error) int {
	switch {
	case errors.Is(err, errOffline):
		return 503
	case errors.Is(err, errMissing):
		return 404
	case errors.Is(err, errDuplicate):
		return 409
	default:
		return 500
	}
}

func apiError(w http.ResponseWriter, err error) {
	writeJSON(w, errorStatus(err), params{"error": err.Error()})
}

func badRequest(w http.ResponseWriter, msg string) { writeJSON(w, 400, params{"error": msg}) }

func (m *manager) handleTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := m.backend().templates(r.Context())
	if err != nil {
		apiError(w, err)
		return
	}
	writeJSON(w, 200, list)
}

func (m *manager) handleList(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.obsSeq++
	reqObs := m.obsSeq
	client, listVersion, removedVersion := m.client, m.version, m.removedVersion
	m.mu.Unlock()
	terms, err := client.list(r.Context(), false)
	if err != nil {
		apiError(w, err)
		return
	}
	home, _ := os.UserHomeDir()
	keys := make([]string, len(terms))
	identities := make([]terminalIdentity, len(terms))
	for i, t := range terms {
		keys[i], _ = resolveWorkspaceKey(t.cwd(), home)
		identities[i] = m.forks.resolve(r.Context(), t)
	}
	items := make([]sessionView, 0, len(terms))
	m.mu.Lock()
	if m.client != client {
		m.mu.Unlock()
		apiError(w, errOffline)
		return
	}
	removed := m.removedVersion != removedVersion
	for i, t := range terms {
		s := m.sessions[t.Address]
		// 列表在途时，不能用旧结果复活已结束的会话。
		if removed && s == nil {
			continue
		}
		// 等值快照也会淘汰旧列表，不依赖展示版本是否变化。
		if s != nil && reqObs < s.fgObs {
			items = append(items, s.view)
			continue
		}
		if s != nil && s.view.StatusSeq > listVersion {
			// 增量事件可能没有 cwd，仍需合并本次静默 cd 刷新。
			if t.Foreground.PID == s.term.Foreground.PID {
				fresh := s.term
				key := s.view.Workspace
				if t.Foreground.Cwd != "" {
					fresh.Foreground.Cwd = t.Foreground.Cwd
					key = keys[i]
				}
				s = m.updateWorkspaceLocked(fresh, key, identities[i], true)
			}
		} else {
			s = m.updateWorkspaceLocked(t, keys[i], identities[i], true)
		}
		s.fgObs = reqObs
		items = append(items, s.view)
	}
	m.mu.Unlock()
	writeJSON(w, 200, items)
}

func (m *manager) herdrSpaceLocked(key string) string {
	var best *liveSession
	for _, s := range m.sessions {
		if s.view.Workspace != key || strings.TrimSpace(s.term.Labels["herdr.space"]) == "" {
			continue
		}
		switch {
		case best == nil:
			best = s
		case s.term.Parent == "" && best.term.Parent != "":
			best = s
		case s.term.Parent != "" && best.term.Parent == "":
			continue
		case cmp.Or(
			s.view.LastActive.Compare(best.view.LastActive),
			cmp.Compare(s.term.CreatedMS, best.term.CreatedMS),
			strings.Compare(best.view.ID, s.view.ID),
		) > 0:
			best = s
		}
	}
	if best == nil {
		return ""
	}
	return best.term.Labels["herdr.space"]
}

func (m *manager) handleCreate(w http.ResponseWriter, r *http.Request) {
	c := m.backend()
	if c == nil {
		apiError(w, errOffline)
		return
	}
	var body struct{ Name, Cwd, Preset, Template, Task string }
	b, err := readBody(w, r)
	if err != nil || len(b) > 0 && json.Unmarshal(b, &body) != nil {
		badRequest(w, "请求体不是合法 JSON")
		return
	}
	name, preset, template := strings.TrimSpace(body.Name), strings.TrimSpace(body.Preset), strings.TrimSpace(body.Template)
	if name != "" && !nameValid(name) {
		badRequest(w, "名称不合法：不能包含 : 或 .，长度不超过 100 字符")
		return
	}
	if template != "" && preset != "" || template == "" && body.Task != "" {
		badRequest(w, "预设与模板互斥，只有模板支持首条任务")
		return
	}
	cwd, err := workspaceDir(body.Cwd)
	if err != nil {
		if errors.Is(err, errHome) {
			apiError(w, err)
		} else {
			badRequest(w, err.Error())
		}
		return
	}
	home, _ := os.UserHomeDir()
	key, err := resolveWorkspaceKey(cwd, home)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	p := params{"cwd": cwd, "no_parent": true, "size": params{"cols": 120, "rows": 40}}
	if template != "" {
		list, err := c.templates(r.Context())
		if err != nil {
			apiError(w, err)
			return
		}
		if !slices.ContainsFunc(list, func(t coreTemplate) bool { return t.Name == template }) {
			badRequest(w, "未知模板")
			return
		}
		argv := []string{template}
		if body.Task != "" {
			argv = append(argv, body.Task)
		}
		p["argv"] = argv
	} else {
		p["keep"] = true
		switch preset {
		case "", "shell":
		case "agy", "codex":
			command := "exec agy --dangerously-skip-permissions"
			if preset == "codex" {
				command = "exec codex --no-daemon --yolo"
			}
			shell := os.Getenv("SHELL")
			if !filepath.IsAbs(shell) {
				shell = "/bin/sh"
			}
			p["argv"] = []string{shell, "-lc", command}
		default:
			badRequest(w, "未知启动预设")
			return
		}
	}
	m.mu.Lock()
	if m.nameTakenLocked(name, "") {
		m.mu.Unlock()
		apiError(w, errDuplicate)
		return
	}
	if name != "" {
		m.pendingNames[name] = true
	}
	m.pendingWorkspaces[key]++
	space := m.herdrSpaceLocked(key)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.pendingNames, name)
		m.pendingWorkspaces[key]--
		if m.pendingWorkspaces[key] == 0 {
			delete(m.pendingWorkspaces, key)
		}
		m.mu.Unlock()
	}()
	if space == "" {
		var id [16]byte
		rand.Read(id[:])
		space = fmt.Sprintf("sp%x", id)
	}
	// 只指定 Space，让 Herdr 为新终端创建独立 Tab。
	p["labels"] = map[string]string{"herdr.space": space}
	var t coreTerminal
	if err = c.call(r.Context(), "terminal.run", p, &t); err != nil {
		apiError(w, err)
		return
	}
	if !localID.MatchString(t.Address) || t.Template != template {
		writeJSON(w, 502, params{"error": "herdr-core 返回的终端地址或模板不匹配", "id": t.Address})
		return
	}
	firstMessage := t.FirstMessage
	m.mu.Lock()
	if t.localLive() {
		if name != "" {
			err = m.store.saveName(t.Address, name)
			if err == nil {
				m.names[t.Address] = name
			}
		}
		if s := m.sessions[t.Address]; s != nil {
			t = s.term
		}
	}
	var v sessionView
	if err == nil && t.localLive() && m.client == c {
		v = m.updateLocked(t, true).view
	} else {
		harness, _ := foregroundHarness(t.Foreground.PID)
		v = projectTerminal(t, name, terminalIdentity{harness: harness})
	}
	m.mu.Unlock()
	if err != nil {
		apiError(w, fmt.Errorf("终端 %s 已创建，保存本地信息失败: %w", t.Address, err))
		return
	}
	result := params{"id": t.Address, "name": v.Name, "cmd": v.Cmd, "cwd": v.Cwd}
	if firstMessage != nil {
		result["firstMessage"] = firstMessage
	}
	writeJSON(w, 200, result)
}

func (m *manager) handleRename(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := m.live(r.Context(), id)
	if err != nil {
		apiError(w, err)
		return
	}
	var body struct{ Name string }
	b, err := readBody(w, r)
	if err != nil || json.Unmarshal(b, &body) != nil {
		badRequest(w, "请求体不是合法 JSON")
		return
	}
	name := strings.TrimSpace(body.Name)
	if !nameValid(name) {
		badRequest(w, "名称不合法：不能包含 : 或 .，长度不超过 100 字符")
		return
	}
	m.mu.Lock()
	switch {
	case m.client == nil:
		err = errOffline
	case m.nameTakenLocked(name, id):
		err = errDuplicate
	default:
		err = m.store.saveName(id, name)
		if err == nil {
			m.names[id] = name
			if s := m.sessions[id]; s != nil {
				t = s.term
			}
			m.updateLocked(t, true)
		}
	}
	m.mu.Unlock()
	if err != nil {
		apiError(w, err)
		return
	}
	writeJSON(w, 200, params{"id": id})
}

func (m *manager) handleClose(w http.ResponseWriter, r *http.Request) {
	if err := m.backend().kill(r.Context(), r.PathValue("id")); err != nil {
		apiError(w, err)
		return
	}
	writeJSON(w, 200, params{"ok": "true"})
}

func (m *manager) handleSeen(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m.mu.Lock()
	c, s := m.client, m.sessions[id]
	m.mu.Unlock()
	if c == nil {
		apiError(w, errOffline)
		return
	}
	if s == nil {
		apiError(w, errMissing)
		return
	}
	var body struct{ Turn uint64 }
	b, err := readBody(w, r)
	if err != nil || len(b) > 0 && json.Unmarshal(b, &body) != nil {
		badRequest(w, "请求体不是合法 JSON")
		return
	}
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	t, err := c.get(r.Context(), id)
	if err == nil && !t.localLive() {
		err = errMissing
	}
	if err != nil {
		apiError(w, err)
		return
	}
	target := t.Turn
	if body.Turn != 0 {
		target = min(body.Turn, t.Turn)
	}
	if target > seenSeq(t) {
		labels := map[string]string{"herdr.seen": strconv.FormatUint(target, 10)}
		var updated coreTerminal
		if err = c.call(r.Context(), "terminal.label", params{"terminal": id, "labels": labels}, &updated); err != nil {
			apiError(w, err)
			return
		}
		if updated.Address != id {
			apiError(w, errMissing)
			return
		}
		t = updated
	}
	m.mu.Lock()
	if m.client == c && m.sessions[id] == s && seenSeq(t) > s.view.SeenSeq {
		term := s.term
		term.Labels = maps.Clone(s.term.Labels)
		if term.Labels == nil {
			term.Labels = make(map[string]string)
		}
		term.Labels["herdr.seen"] = t.Labels["herdr.seen"]
		m.updateLocked(term, true)
	}
	m.mu.Unlock()
	writeJSON(w, 200, params{"id": id, "seenSeq": seenSeq(t)})
}
