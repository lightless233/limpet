package main

import (
	"bytes"
	"encoding/json"
	"time"
)

const (
	wsReadLimit  = 1 << 20
	frameBudget  = 2 * time.Second
	pingInterval = 20 * time.Second
	pingTimeout  = 60 * time.Second
)

type harnessStatus struct {
	State     string `json:"state"`
	Kind      string `json:"kind,omitempty"`
	App       string `json:"app,omitempty"`
	Progress  *int   `json:"progress,omitempty"`
	Message   string `json:"message,omitempty"`
	UpdatedAt int64  `json:"updatedAt"`
}

type resizeMsg struct {
	Cols       uint16 `json:"cols"`
	Rows       uint16 `json:"rows"`
	Restore    bool   `json:"restore,omitempty"`
	FullWidth  bool   `json:"fullWidth,omitempty"`
	FitCols    uint16 `json:"fitCols,omitempty"`
	FitRows    uint16 `json:"fitRows,omitempty"`
	Immediate  bool   `json:"immediate,omitempty"`
	ExpandOnly bool   `json:"expandOnly,omitempty"`
}

type sizeMsg struct {
	Type      string `json:"type"`
	Cols      uint16 `json:"cols,omitempty"`
	Rows      uint16 `json:"rows,omitempty"`
	FullWidth bool   `json:"fullWidth,omitempty"`
}

type fullWidthMsg struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

const (
	widthEnabled = "enabled"
	widthWidest  = "already_widest"
	widthExited  = "exited"
)

type viewerDims struct {
	Cols uint16
	Rows uint16
}

func (d viewerDims) valid() bool { return d.Cols >= 2 && d.Cols <= 500 && d.Rows >= 2 && d.Rows <= 200 }

// decodeResize 要求两个维度显式存在，区分清空申报与缺失字段。
func decodeResize(payload []byte) (string, resizeMsg, bool) {
	var rm struct {
		Type       string          `json:"type"`
		Cols       *uint16         `json:"cols"`
		Rows       *uint16         `json:"rows"`
		Restore    json.RawMessage `json:"restore"`
		FullWidth  json.RawMessage `json:"fullWidth"`
		FitCols    json.RawMessage `json:"fitCols"`
		FitRows    json.RawMessage `json:"fitRows"`
		Immediate  json.RawMessage `json:"immediate"`
		ExpandOnly json.RawMessage `json:"expandOnly"`
	}
	if json.Unmarshal(payload, &rm) != nil || rm.Cols == nil || rm.Rows == nil {
		return "", resizeMsg{}, false
	}
	msg := resizeMsg{Cols: *rm.Cols, Rows: *rm.Rows}
	for _, field := range []struct {
		raw  json.RawMessage
		dest any
	}{
		{rm.Restore, &msg.Restore},
		{rm.FullWidth, &msg.FullWidth},
		{rm.FitCols, &msg.FitCols},
		{rm.FitRows, &msg.FitRows},
		{rm.Immediate, &msg.Immediate},
		{rm.ExpandOnly, &msg.ExpandOnly},
	} {
		if len(field.raw) != 0 && (string(field.raw) == "null" || json.Unmarshal(field.raw, field.dest) != nil) {
			return "", resizeMsg{}, false
		}
	}
	dims := viewerDims{msg.Cols, msg.Rows}
	fit := viewerDims{msg.FitCols, msg.FitRows}
	if dims == (viewerDims{}) {
		if msg.Immediate || msg.ExpandOnly {
			return "", resizeMsg{}, false
		}
		if msg.FullWidth {
			return rm.Type, msg, !msg.Restore && fit.valid()
		}
		return rm.Type, msg, fit == (viewerDims{})
	}
	msg.Restore = false
	return rm.Type, msg, dims.valid() && !msg.FullWidth && fit == (viewerDims{}) && !(msg.Immediate && msg.ExpandOnly)
}

func isTerminalReportOnly(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for i := 0; i < len(b); {
		n := consumeTerminalReport(b[i:])
		if n == 0 {
			return false
		}
		i += n
	}
	return true
}

func consumeTerminalReport(b []byte) int {
	if len(b) < 3 || b[0] != 0x1b {
		return 0
	}
	switch b[1] {
	case '[':
		return consumeCSIReport(b)
	case ']':
		return consumeOSCReport(b)
	case 'P':
		return consumeSTTerminated(b, 2)
	case '_':
		if len(b) >= 5 && b[2] == 'G' {
			return consumeSTTerminated(b, 3)
		}
	}
	return 0
}

func consumeCSIReport(b []byte) int {
	if b[2] == 'I' || b[2] == 'O' {
		return 3
	}
	i := 2
	var prefix byte
	if b[i] == '?' || b[i] == '>' {
		prefix = b[i]
		i++
	}
	if i >= len(b) || b[i] < '0' || b[i] > '9' {
		return 0
	}
	groups := 0
	firstStart, firstEnd := i, i
	for {
		dStart := i
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
		if i == dStart {
			return 0
		}
		if groups == 0 {
			firstStart, firstEnd = dStart, i
		}
		groups++
		if i < len(b) && b[i] == ';' {
			i++
			continue
		}
		break
	}
	if i >= len(b) {
		return 0
	}
	if b[i] == '$' {
		if i+1 < len(b) && b[i+1] == 'y' && (prefix == 0 || prefix == '?') && groups == 2 {
			return i + 2
		}
		return 0
	}
	switch b[i] {
	case 'u':
		if prefix == '?' && groups == 1 {
			return i + 1
		}
	case 'c':
		if prefix == '?' || prefix == '>' {
			return i + 1
		}
	case 'R':
		if (prefix == 0 || prefix == '?') && groups == 2 {
			return i + 1
		}
	case 'n':
		if (prefix == 0 || prefix == '?') && groups >= 1 {
			return i + 1
		}
	case 't':
		if prefix == 0 && groups == 3 && firstEnd-firstStart == 1 &&
			(b[firstStart] == '4' || b[firstStart] == '6' || b[firstStart] == '8') {
			return i + 1
		}
	}
	return 0
}

func consumeOSCReport(b []byte) int {
	rest := b[2:]
	offset := 0
	for _, p := range [][]byte{[]byte("4;"), []byte("10;"), []byte("11;"), []byte("12;")} {
		if bytes.HasPrefix(rest, p) {
			offset = 2 + len(p)
			break
		}
	}
	if offset == 0 {
		return 0
	}
	for j := offset; j < len(b); j++ {
		if b[j] == 0x07 {
			return j + 1
		}
		if b[j] == 0x1b {
			if j+1 < len(b) && b[j+1] == '\\' {
				return j + 2
			}
			return 0
		}
		if b[j] < 0x20 || b[j] == 0x7f {
			return 0
		}
	}
	return 0
}

func consumeSTTerminated(b []byte, start int) int {
	for j := start; j < len(b); j++ {
		if b[j] == 0x1b {
			if j+1 < len(b) && b[j+1] == '\\' {
				return j + 2
			}
			return 0
		}
		if b[j] < 0x20 || b[j] == 0x7f {
			return 0
		}
	}
	return 0
}
