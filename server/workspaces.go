package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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
	switch {
	case key == "~":
		return "", nil
	case key == tempWorkspaceKey || strings.HasPrefix(key, tempWorkspaceKey+"/"):
		return tempWorkspaceKey, nil
	default:
		return key, nil
	}
}

// registerSessionLocked publishes both caches only after SQLite commits.
func (m *manager) registerSessionLocked(id string, reg regEntry) error {
	previous, registered := m.registry[id]
	writeSession := !registered || previous != reg
	var key string
	var updated time.Time
	if reg.Cwd != "" {
		home, _ := os.UserHomeDir()
		var err error
		key, err = normalizeWorkspaceKey(reg.Cwd, home)
		if err != nil {
			return fmt.Errorf("登记会话 %s: %w", id, err)
		}
		if key != tempWorkspaceKey {
			updated = reg.CreatedAt
			if updated.IsZero() {
				updated = time.Now()
			}
			if !updated.After(m.openWorkspaces[key]) {
				updated = time.Time{}
			}
		}
	}
	if !writeSession && updated.IsZero() {
		return nil
	}
	if err := m.store.registerSession(id, reg, writeSession, key, updated); err != nil {
		return fmt.Errorf("登记会话失败 (%s): %w", m.store.path, err)
	}
	m.registry[id] = reg
	if !updated.IsZero() {
		m.openWorkspaces[key] = updated.UTC()
	}
	return nil
}

func (m *manager) advanceWorkspaceActivityLocked(id string, activity time.Time) {
	cwd := m.registry[id].Cwd
	if activity.IsZero() || cwd == "" {
		return
	}
	home, _ := os.UserHomeDir()
	key, err := normalizeWorkspaceKey(cwd, home)
	if err != nil {
		log.Printf("更新会话 %s 的工作区活动时间: %v", id, err)
		return
	}
	if updated, open := m.openWorkspaces[key]; !open || key == tempWorkspaceKey || !activity.After(updated) {
		return
	}
	m.openWorkspaces[key] = activity
	if err := m.store.advanceWorkspaceActivity(key, activity); err != nil {
		log.Printf("更新工作区 %q (%s) 的活动时间: %v", key, m.store.path, err)
	}
}

type openWorkspace struct {
	Key       string    `json:"key"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (m *manager) openWorkspaceSnapshotLocked() []openWorkspace {
	result := make([]openWorkspace, 0, len(m.openWorkspaces))
	for key, updated := range m.openWorkspaces {
		result = append(result, openWorkspace{Key: key, UpdatedAt: updated})
	}
	slices.SortFunc(result, func(a, b openWorkspace) int { return cmp.Compare(a.Key, b.Key) })
	return result
}

func (m *manager) handleOpenWorkspaces(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	result := m.openWorkspaceSnapshotLocked()
	m.mu.Unlock()
	writeJSON(w, http.StatusOK, result)
}

type workspaceCloseResult struct {
	Key        string          `json:"key"`
	ClosedIDs  []string        `json:"closedIds"`
	FailedIDs  []string        `json:"failedIds,omitempty"`
	Removed    bool            `json:"removed"`
	Workspaces []openWorkspace `json:"workspaces"`
	Error      string          `json:"error,omitempty"`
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
	status, result := m.closeWorkspace(key, home, body.ExpectedIDs)
	writeJSON(w, status, result)
}

// The caller holds m.mu. Empty legacy cwd has no known workspace.
func (m *manager) sessionMatchesWorkspace(id, key, home string) bool {
	cwd := m.registry[id].Cwd
	if cwd == "" {
		return false
	}
	normalized, err := normalizeWorkspaceKey(cwd, home)
	return err == nil && normalized == key
}

func (m *manager) workspacePendingLocked(key string) bool {
	for _, pending := range m.pendingWorkspaces {
		if pending == key {
			return true
		}
	}
	return false
}

func (m *manager) closeWorkspace(key, home string, expected *[]string) (int, workspaceCloseResult) {
	result := workspaceCloseResult{Key: key, ClosedIDs: []string{}}
	replyLocked := func(status int, message string) (int, workspaceCloseResult) {
		result.Error = message
		result.Workspaces = m.openWorkspaceSnapshotLocked()
		return status, result
	}
	abortScan := func(status int, message string) (int, workspaceCloseResult) {
		defer m.mu.Unlock()
		return replyLocked(status, message)
	}
	_, scanErr := m.scanWorkers(false)
	m.mu.Lock()
	if scanErr != nil {
		return abortScan(http.StatusServiceUnavailable, "扫描 worker 失败："+scanErr.Error())
	}
	if m.workspacePendingLocked(key) {
		return abortScan(http.StatusConflict, "该工作区有新会话正在启动，请稍后重试")
	}
	var ids []string
	for id := range m.sessions {
		if m.registry[id].Cwd == "" {
			return abortScan(http.StatusServiceUnavailable, "无法确认会话 "+id+" 的工作目录，请刷新后重试")
		}
		if m.sessionMatchesWorkspace(id, key, home) {
			if expected != nil && !slices.Contains(*expected, id) {
				return abortScan(http.StatusConflict, "该工作区有新会话启动，请确认最新会话数后重试")
			}
			ids = append(ids, id)
		}
	}
	for id := range m.drainingSockets {
		if m.sessionMatchesWorkspace(id, key, home) {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()

	slices.Sort(ids)
	results := make([]error, len(ids))
	var workers sync.WaitGroup
	for i, id := range ids {
		workers.Go(func() {
			err := m.closeSession(id)
			if errors.Is(err, errNotFound) {
				_, statErr := os.Lstat(filepath.Join(m.workersDir, id+".sock"))
				if errors.Is(statErr, os.ErrNotExist) {
					err = nil
				} else if statErr != nil {
					err = fmt.Errorf("检查 worker socket: %w", statErr)
				}
			}
			results[i] = err
		})
	}
	workers.Wait()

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
	m.mu.Lock()
	defer m.mu.Unlock()
	if closeErr != nil {
		return replyLocked(http.StatusServiceUnavailable, fmt.Sprintf(
			"已关闭 %d 个会话，%d 个会话关闭失败：%s", len(result.ClosedIDs), len(result.FailedIDs), closeErr))
	}

	m.orderMu.Lock()
	defer m.orderMu.Unlock()
	const conflict = "关闭期间该工作区有新会话启动或仍在收尾，请确认最新会话后重试"
	if m.workspacePendingLocked(key) {
		return replyLocked(http.StatusConflict, conflict)
	}
	for id := range m.sessions {
		if m.sessionMatchesWorkspace(id, key, home) {
			return replyLocked(http.StatusConflict, conflict)
		}
	}
	for id := range m.drainingSockets {
		if m.sessionMatchesWorkspace(id, key, home) {
			return replyLocked(http.StatusConflict, conflict)
		}
	}
	if err := m.store.removeWorkspace(key); err != nil {
		return replyLocked(http.StatusInternalServerError, fmt.Sprintf("清理工作区 %q (%s): %v", key, m.store.path, err))
	}

	result.Removed = key != tempWorkspaceKey
	if result.Removed {
		delete(m.openWorkspaces, key)
	}
	workspaces := slices.DeleteFunc(slices.Clone(m.order.Workspaces), func(item string) bool { return item == key })
	sessions := maps.Clone(m.order.Sessions)
	delete(sessions, key)
	m.order = sessionOrder{Workspaces: workspaces, Sessions: sessions}
	return replyLocked(http.StatusOK, "")
}
