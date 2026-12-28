package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

func normalizeWorkspaceKey(cwd, home string) (string, error) {
	if strings.ContainsRune(cwd, 0) {
		return "", errors.New("工作区路径不能包含 NUL")
	}
	if cwd == "" || cwd == "~" {
		return "", nil
	}
	if suffix, ok := strings.CutPrefix(cwd, "~/"); ok {
		if home == "" {
			return "", errHome
		}
		cwd = filepath.Join(home, suffix)
	}
	if !filepath.IsAbs(cwd) {
		return "", errors.New("工作区路径必须是绝对路径或以 ~/ 开头")
	}
	key := displayCwd(filepath.Clean(cwd), home)
	if key == "~" {
		return "", nil
	}
	return key, nil
}

func resolveWorkspaceKey(raw, home string) (string, error) {
	fallback, err := normalizeWorkspaceKey(raw, home)
	if err != nil || fallback == "" {
		return fallback, err
	}
	dir := fallback
	if suffix, ok := strings.CutPrefix(dir, "~/"); ok {
		dir = filepath.Join(home, suffix)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return fallback, nil
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fallback, nil
	}
	if resolved, err := filepath.EvalSymlinks(home); home != "" && err == nil {
		home = resolved
	}
	if real == home {
		return "", nil
	}
	if !slices.Contains(strings.Split(real, "/"), ".git") {
		for current := real; current != home; current = filepath.Dir(current) {
			marker, err := os.Stat(filepath.Join(current, ".git"))
			if err == nil && (marker.IsDir() || marker.Mode().IsRegular()) {
				return displayCwd(current, home), nil
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fallback, nil
			}
			if current == filepath.Dir(current) {
				break
			}
		}
	}
	return displayCwd(real, home), nil
}

type workspaceCloseResult struct {
	Key       string   `json:"key"`
	ClosedIDs []string `json:"closedIds"`
	FailedIDs []string `json:"failedIds,omitempty"`
	Removed   bool     `json:"removed"`
	Error     string   `json:"error,omitempty"`
}

func (m *manager) handleCloseWorkspace(w http.ResponseWriter, r *http.Request) {
	data, err := readBody(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "读取请求体失败：" + err.Error()})
		return
	}
	var body struct {
		Key         *string   `json:"key"`
		ExpectedIDs *[]string `json:"expectedSessionIds"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON：" + err.Error()})
		return
	}
	if body.Key == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少工作区 key"})
		return
	}
	home, _ := os.UserHomeDir()
	key, err := normalizeWorkspaceKey(*body.Key, home)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	status, result := m.closeWorkspace(r.Context(), key, home, body.ExpectedIDs)
	writeJSON(w, status, result)
}

func (m *manager) handleWorkspaces(w http.ResponseWriter, r *http.Request) {
	terms, err := m.backend().list(r.Context(), true)
	if err != nil {
		apiError(w, err)
		return
	}
	home, _ := os.UserHomeDir()
	recent := make(map[string]time.Time)
	for _, t := range terms {
		dir := t.Cwd
		if t.localLive() {
			dir = t.cwd()
		}
		if !filepath.IsAbs(dir) {
			continue
		}
		if _, err := workspaceDir(dir); err != nil {
			continue
		}
		key, err := resolveWorkspaceKey(dir, home)
		if err != nil || key == "" {
			continue
		}
		when := time.UnixMilli(max(t.CreatedMS, t.StatusMS, t.FinishedMS))
		m.mu.Lock()
		if s := m.sessions[t.Address]; s != nil && s.view.LastActive.After(when) {
			when = s.view.LastActive
		}
		m.mu.Unlock()
		if when.After(recent[key]) {
			recent[key] = when
		}
	}
	out := slices.AppendSeq(make([]string, 0, len(recent)), maps.Keys(recent))
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(recent[b].Compare(recent[a]), strings.Compare(a, b)) })
	writeJSON(w, 200, out)
}

func (m *manager) closeWorkspace(ctx context.Context, key, home string, expected *[]string) (int, workspaceCloseResult) {
	result := workspaceCloseResult{Key: key, ClosedIDs: []string{}}
	reply := func(status int, message string) (int, workspaceCloseResult) {
		result.Error = message

		return status, result
	}
	c := m.backend()
	terms, err := c.list(ctx, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		return reply(503, err.Error())
	}
	if m.pendingWorkspaces[key] > 0 {
		return reply(409, "该工作区有新会话正在启动，请稍后重试")
	}
	targets := map[string]bool{}
	live := map[string]coreTerminal{}
	for _, t := range terms {
		live[t.Address] = t
		k, err := resolveWorkspaceKey(t.cwd(), home)
		if err != nil || t.cwd() == "" {
			return reply(503, "无法确认会话 "+t.Address+" 的工作目录")
		}
		if k == key {
			if expected == nil || !slices.Contains(*expected, t.Address) {
				return reply(409, "该工作区有新会话启动，请确认最新会话数后重试")
			}
			targets[t.Address] = true
		}
	}
	var affected []string
	for id, t := range live {
		if targets[id] {
			continue
		}
		for child, depth := t, 0; child.DieWithParent && depth < len(live); depth++ {
			if targets[child.Parent] {
				harness, _ := foregroundHarness(t.Foreground.PID)
				affected = append(affected, fmt.Sprintf("%s (%s)", projectTerminal(t, m.names[id], terminalIdentity{harness: harness}).Name, id))
				break
			}
			child = live[child.Parent]
		}
	}
	if len(affected) > 0 {
		slices.Sort(affected)
		return reply(409, "关闭会连带终止其他工作区的子终端："+strings.Join(affected, "、"))
	}
	m.mu.Unlock()
	ids := slices.Sorted(maps.Keys(targets))
	results := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			if err := c.kill(ctx, id); !errors.Is(err, errMissing) {
				results[i] = err
			}
		})
	}
	wg.Wait()
	remaining, checkErr := c.list(ctx, false)
	m.mu.Lock()
	var closeErr error
	for i, err := range results {
		id := ids[i]
		if err == nil {
			result.ClosedIDs = append(result.ClosedIDs, id)
		} else {
			result.FailedIDs = append(result.FailedIDs, id)
			closeErr = errors.Join(closeErr, fmt.Errorf("%s: %w", id, err))
		}
	}
	if closeErr != nil {
		return reply(http.StatusServiceUnavailable, fmt.Sprintf(
			"已关闭 %d 个会话，%d 个会话关闭失败：%s", len(result.ClosedIDs), len(result.FailedIDs), closeErr))
	}

	m.orderMu.Lock()
	defer m.orderMu.Unlock()
	const conflict = "关闭期间该工作区有新会话启动或仍在收尾，请确认最新会话后重试"

	if checkErr != nil {
		return reply(503, checkErr.Error())
	}
	if m.pendingWorkspaces[key] > 0 {
		return reply(409, conflict)
	}
	for _, t := range remaining {
		k, err := resolveWorkspaceKey(t.cwd(), home)
		if err != nil || t.cwd() == "" {
			return reply(503, "无法确认会话 "+t.Address+" 的工作目录")
		}
		if k == key {
			return reply(409, conflict)
		}
	}
	if err := m.store.removeWorkspace(key); err != nil {
		return reply(http.StatusInternalServerError, fmt.Sprintf("清理工作区 %q (%s): %v", key, m.store.path, err))
	}

	result.Removed = true
	workspaces := slices.DeleteFunc(slices.Clone(m.order.Workspaces), func(item string) bool { return item == key })
	sessions := maps.Clone(m.order.Sessions)
	delete(sessions, key)
	m.order = sessionOrder{Workspaces: workspaces, Sessions: sessions}
	return reply(http.StatusOK, "")
}
