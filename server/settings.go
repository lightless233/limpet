package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultScrollback = 10000
	maxScrollback     = 1000000
)

func validScrollback(lines *int) bool {
	return lines != nil && *lines >= 0 && *lines <= maxScrollback
}

func parseScrollback(data []byte) (int, error) {
	var settings struct {
		Scrollback *int `json:"scrollback"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return 0, err
	}
	if !validScrollback(settings.Scrollback) {
		return 0, errors.New("回滚行数必须为 0 到 1000000 之间的整数")
	}
	return *settings.Scrollback, nil
}

func readScrollback(path string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	return readStoreValue(ctx, path, 500*time.Millisecond,
		func(ctx context.Context, tx *sql.Tx) (int, error) {
			return queryScrollback(ctx, tx)
		},
		func() (int, error) {
			legacy := filepath.Join(filepath.Dir(path), "settings.json")
			data, err := os.ReadFile(legacy)
			if errors.Is(err, os.ErrNotExist) {
				return defaultScrollback, nil
			}
			if err != nil {
				return 0, err
			}
			lines, err := parseScrollback(data)
			if err != nil {
				return 0, fmt.Errorf("解析 %s: %w", legacy, err)
			}
			return lines, nil
		})
}

type scrollbackSetting struct {
	Scrollback int `json:"scrollback"`
}

type settingsResult struct {
	scrollbackSetting
	Applied     int `json:"applied"`
	Unsupported int `json:"unsupported"`
	Failed      int `json:"failed"`
}

func (m *manager) currentScrollback() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.scrollback
}

func (m *manager) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, scrollbackSetting{Scrollback: m.currentScrollback()})
}

func (m *manager) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	data, err := readBody(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "读取请求体失败"})
		return
	}
	lines, err := parseScrollback(data)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	result, err := m.saveScrollback(lines)
	if err != nil {
		log.Printf("保存设置失败: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存设置失败"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (m *manager) saveScrollback(lines int) (settingsResult, error) {
	m.settingsMu.Lock()
	defer m.settingsMu.Unlock()
	result := settingsResult{scrollbackSetting: scrollbackSetting{Scrollback: lines}}
	if err := writeScrollback(m.store.db, lines); err != nil {
		return result, fmt.Errorf("写入 %s: %w", m.store.path, err)
	}
	m.mu.Lock()
	m.scrollback = lines
	m.mu.Unlock()
	_, _ = m.scanWorkers(false)
	m.mu.Lock()
	workers := make([]*workerHandle, 0, len(m.sessions))
	for _, h := range m.sessions {
		workers = append(workers, h)
	}
	m.mu.Unlock()

	for _, h := range workers {
		applied, err := m.syncWorkerScrollback(h, lines)
		switch {
		case staleSocket(err):
		case err != nil:
			result.Failed++
		case applied:
			result.Applied++
		default:
			result.Unsupported++
		}
	}
	return result, nil
}

func (m *manager) syncWorkerScrollback(h *workerHandle, lines int) (bool, error) {
	ack, err := workerOp(h.socketPath, handshakeReq{Op: scrollbackOp, UUID: h.uuid, Scrollback: &lines}, frameBudget)
	if staleSocket(err) {
		m.dropStale(h.uuid, h)
		return false, err
	}
	if err == nil {
		if ack.Op != scrollbackOp || ack.UUID != h.uuid {
			err = fmt.Errorf("应答身份或操作不符 (uuid=%q, op=%q)", ack.UUID, ack.Op)
		} else if ack.OK {
			return true, nil
		} else if ack.Reason == "未知 worker 操作" {
			return false, nil
		} else {
			err = fmt.Errorf("worker 拒绝请求: %q", ack.Reason)
		}
	}
	log.Printf("同步 worker %s 的回滚行数失败: %v", h.uuid, err)
	return false, err
}
