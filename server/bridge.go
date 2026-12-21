package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// 每个 viewer 只用一个尺寸源。订阅回退只需保留最新尺寸。
type terminalViewer struct {
	id      string
	sizes   chan viewerDims
	stopped chan bool
}

func (v *terminalViewer) stop(ended bool) {
	select {
	case v.stopped <- ended:
	default:
	}
}

func (v *terminalViewer) resize(cols, rows uint16) {
	if v.sizes == nil {
		return
	}
	select {
	case <-v.sizes:
	default:
	}
	v.sizes <- viewerDims{cols, rows}
}

func (m *manager) handleWS(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := m.live(r.Context(), id)
	if err != nil {
		apiError(w, err)
		return
	}
	c, a, err := attachCore(r.Context(), m.socket, t, m.currentScrollback())
	if err != nil {
		apiError(w, err)
		return
	}
	defer c.Close()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(wsReadLimit)
	v := &terminalViewer{id: id, stopped: make(chan bool, 1)}
	if !a.ResizeNotifications {
		v.sizes = make(chan viewerDims, 1)
	}
	m.mu.Lock()
	m.viewers[v] = struct{}{}
	if s := m.sessions[id]; s != nil {
		s.view.Attached = true
	}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.viewers, v)
		for other := range m.viewers {
			if other.id == id {
				return
			}
		}
		if s := m.sessions[id]; s != nil {
			s.view.Attached = false
		}
	}()
	m.relay(r.Context(), ws, c, a, v)
}

type browserInput struct {
	kind websocket.MessageType
	data []byte
}

func (m *manager) relay(parent context.Context, ws *websocket.Conn, c *coreConn, a coreAttach, v *terminalViewer) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	input := make(chan browserInput)
	frames := make(chan coreFrame)
	go func() {
		defer close(input)
		for {
			kind, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			select {
			case input <- browserInput{kind, b}:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		defer close(frames)
		for {
			f, err := c.read()
			if err != nil || f.channel != a.Channel || f.kind == coreClose {
				return
			}
			select {
			case frames <- f:
			case <-ctx.Done():
				return
			}
		}
	}()
	closeWS := func(code websocket.StatusCode, reason string) {
		c.Close()
		_ = ws.Close(code, reason)
	}
	write := func(kind websocket.MessageType, b []byte) bool {
		deadline, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		if err := ws.Write(deadline, kind, b); err != nil {
			if deadline.Err() == context.DeadlineExceeded {
				log.Printf("终端 %s WS 写入超时: %v", v.id, err)
				closeWS(4001, "too slow")
			}
			return false
		}
		return true
	}
	control := func(msg any) bool {
		b, _ := json.Marshal(msg)
		return write(websocket.MessageText, b)
	}
	remote := viewerDims{a.Terminal.Cols, a.Terminal.Rows}
	locked := true
	live := false
	if !control(sizeMsg{Type: "ready", Cols: remote.Cols, Rows: remote.Rows, FullWidth: true}) {
		return
	}
	send := func(kind byte, data []byte) bool {
		if err := c.send(a.Channel, kind, data); err != nil {
			log.Printf("终端 %s 写入上游失败: %v", v.id, err)
			closeWS(1011, "upstream disconnected")
			return false
		}
		return true
	}
	resize := func(d viewerDims) bool {
		remote = d
		b := binary.LittleEndian.AppendUint16(nil, d.Cols)
		return send(coreResize, binary.LittleEndian.AppendUint16(b, d.Rows))
	}
	follow := func(d viewerDims) bool {
		if d == remote {
			return true
		}
		remote = d
		return !locked || resize(d) && control(sizeMsg{Type: "size", Cols: d.Cols, Rows: d.Rows})
	}
	handleWidth := func(msg resizeMsg) bool {
		dims := viewerDims{msg.Cols, msg.Rows}
		status := widthEnabled
		switch {
		case msg.FullWidth:
			locked = true
			if msg.FitCols >= 80 && remote.Cols <= msg.FitCols {
				locked = false
				status = widthWidest
			} else if msg.FitCols < 80 && remote.Cols < 120 {
				if !follow(viewerDims{120, max(remote.Rows, msg.FitRows)}) {
					return false
				}
			}
		case msg.Cols == 0:
			locked = true
			return true
		case msg.ExpandOnly:
			if msg.Cols >= remote.Cols {
				locked = false
				status = widthExited
				if msg.Cols > remote.Cols && !resize(dims) {
					return false
				}
			}
		default:
			locked = false
			return resize(dims)
		}
		return control(fullWidthMsg{Type: "fullWidth", Status: status})
	}
	finish := func(ended bool) {
		if ended {
			closeWS(1000, "finished")
		} else {
			closeWS(1011, "upstream disconnected")
		}
	}
	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	watchdog := time.NewTimer(pingTimeout)
	defer watchdog.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ended := <-v.stopped:
			finish(ended)
			return
		case <-watchdog.C:
			closeWS(4002, "heartbeat timeout")
			return
		case <-ping.C:
			if !control(params{"type": "ping"}) {
				return
			}
		case d := <-v.sizes:
			if !follow(d) {
				return
			}
		case in, ok := <-input:
			if !ok {
				return
			}
			watchdog.Reset(pingTimeout)
			if in.kind == websocket.MessageText {
				if typ, msg, valid := decodeResize(in.data); valid && typ == "resize" && !handleWidth(msg) {
					return
				}
				continue
			}
			kind := coreData
			if a.AutomaticInput && isTerminalReportOnly(in.data) {
				kind = coreAutomatic
			}
			if !send(kind, in.data) {
				return
			}
			if kind == coreData {
				m.activity(v.id)
			}
		case f, ok := <-frames:
			if !ok {
				c.Close()
				select {
				case ended := <-v.stopped:
					finish(ended)
					return
				default:
				}
				term, err := m.backend().get(ctx, v.id)
				finish(errors.Is(err, errMissing) || err == nil && term.State == "finished")
				return
			}
			switch f.kind {
			case coreResize:
				if a.ResizeNotifications {
					if len(f.data) != 4 {
						finish(false)
						return
					}
					if !follow(viewerDims{binary.LittleEndian.Uint16(f.data), binary.LittleEndian.Uint16(f.data[2:])}) {
						return
					}
				}
			case coreData:
				if !write(websocket.MessageBinary, f.data) {
					return
				}
				if live {
					m.activity(v.id)
				}
				if err := c.credit(f); err != nil {
					finish(false)
					return
				}
				// 0.1.23 首绘按 16 KiB 分块；整块收尾时识别末尾的键盘模式恢复序列。
				if !live && (len(f.data) < 16<<10 || bytes.HasSuffix(f.data, []byte("\x1b[?9001l")) || bytes.HasSuffix(f.data, []byte("\x1b[?9001h"))) {
					if !control(params{"type": "live"}) {
						return
					}
					live = true
				}
			}
		}
	}
}

func (m *manager) activity(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[id]; s != nil {
		if now := time.Now().UTC(); now.After(s.view.LastActive) {
			s.view.LastActive = now
		}
	}
}
