package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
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
	return result, nil
}
