package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func attachMock(t *testing.T, srv *httptest.Server, l *net.UnixListener, notifications, automatic bool) (*websocket.Conn, *coreConn) {
	t.Helper()
	type result struct {
		ws  *websocket.Conn
		err error
	}
	ready := make(chan result, 1)
	go func() {
		ws, _, err := websocket.Dial(t.Context(), srv.URL+"/api/ws/term/t1", nil)
		ready <- result{ws, err}
	}()
	c := acceptCore(t, l)
	req := mockRPC(t, c, "terminal.attach")
	if req.Params.History != 10000 || req.Params.Observe || !req.Params.Resumed || !req.Params.ResizeNotifications || req.Params.Cols != 100 || req.Params.Rows != 30 {
		t.Fatal(req)
	}
	term := terminal("t1", "/tmp")
	term["cols"] = 120
	answer(t, c, req, params{"channel": 9, "terminal": term, "resize_notifications": notifications, "automatic_input": automatic})
	r := <-ready
	if r.err != nil {
		t.Fatal(r.err)
	}
	t.Cleanup(func() { r.ws.CloseNow() })
	wsRead(t, r.ws, 1, `"type":"ready"`, `"cols":120`, `"fullWidth":true`)
	return r.ws, c
}

func testBridge(t *testing.T) (*manager, *net.UnixListener, *coreConn, *httptest.Server) {
	t.Helper()
	term := terminal("t1", "/tmp")
	m, l, c := startMock(t, term)
	respond(t, c, func(r mockRequest) any {
		if r.Method != "terminal.get" {
			t.Errorf("unexpected %v", r)
		}
		return term
	})
	srv := httptest.NewServer(m.handler())
	t.Cleanup(srv.Close)
	return m, l, c, srv
}

func sendWS(t *testing.T, ws *websocket.Conn, kind websocket.MessageType, msg string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := ws.Write(ctx, kind, []byte(msg)); err != nil {
		t.Fatal(err)
	}
}

func requireClosed(t *testing.T, ws *websocket.Conn, want websocket.StatusCode) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != want {
		t.Fatalf("close want %d: %v", want, err)
	}
}

func TestAttachFramesAndWidth(t *testing.T) {
	m, l, events, srv := testBridge(t)
	ws, c := attachMock(t, srv, l, true, true)
	for _, chunk := range [][]byte{bytes.Repeat([]byte("a"), 16384), []byte("paint")} {
		if err := c.send(9, 0, chunk); err != nil {
			t.Fatal(err)
		}
		if b := wsRead(t, ws, 2); !bytes.Equal(b, chunk) {
			t.Fatal("output changed")
		}
		if n := binary.LittleEndian.Uint32(mockFrame(t, c, 9, 1)); int(n) != len(chunk) {
			t.Fatal(n)
		}
	}
	wsRead(t, ws, 1, `"type":"live"`)
	for kind, msg := range map[byte]string{6: "\x1b[?5u", 0: "abc"} {
		sendWS(t, ws, 2, msg)
		if b := mockFrame(t, c, 9, kind); string(b) != msg {
			t.Fatal(b)
		}
	}
	if err := events.send(7, 0, []byte(`{"method":"event","params":{"type":"size","terminal":"t1","seq":1,"data":{"cols":80,"rows":24}}}
`)); err != nil {
		t.Fatal(err)
	}
	sendWS(t, ws, 1, `{"type":"resize","cols":0,"rows":0}`)
	size := []byte{150, 0, 45, 0}
	if err := c.send(9, 3, size); err != nil {
		t.Fatal(err)
	}
	if got := mockFrame(t, c, 9, 3); !bytes.Equal(got, size) {
		t.Fatal(got)
	}
	wsRead(t, ws, 1, `"cols":150`)
	for _, tc := range []struct{ body, status string }{
		{`{"type":"resize","cols":140,"rows":40,"expandOnly":true}`, "enabled"},
		{`{"type":"resize","cols":150,"rows":40,"expandOnly":true}`, "exited"},
		{`{"type":"resize","cols":160,"rows":40,"expandOnly":true}`, "exited"},
		{`{"type":"resize","cols":0,"rows":0,"fullWidth":true,"fitCols":160,"fitRows":40}`, "already_widest"},
	} {
		sendWS(t, ws, 1, tc.body)
		wsRead(t, ws, 1, `"type":"fullWidth"`, tc.status)
	}
	if got := mockFrame(t, c, 9, 3); !bytes.Equal(got, []byte{160, 0, 40, 0}) {
		t.Fatal(got)
	}
	m.change(coreEvent{Type: "finished", Terminal: "t1"})
	requireClosed(t, ws, 1000)
}

func TestAttachRetryAndFallback(t *testing.T) {
	m, l, _, srv := testBridge(t)
	ws, c := attachMock(t, srv, l, false, false)
	sendWS(t, ws, websocket.MessageBinary, "\x1b[?5u")
	if got := mockFrame(t, c, 9, coreData); string(got) != "\x1b[?5u" {
		t.Fatalf("automatic input fallback %q", got)
	}
	m.change(coreEvent{Type: "size", Terminal: "t1", Data: []byte(`{"cols":95,"rows":40}`)})
	if got := mockFrame(t, c, 9, 3); !bytes.Equal(got, []byte{95, 0, 40, 0}) {
		t.Fatal(got)
	}
	wsRead(t, ws, 1, `"cols":95`)
	sendWS(t, ws, 1, `{"type":"resize","cols":0,"rows":0,"fullWidth":true,"fitCols":40,"fitRows":41}`)
	if got := mockFrame(t, c, 9, 3); !bytes.Equal(got, []byte{120, 0, 41, 0}) {
		t.Fatal(got)
	}
	wsRead(t, ws, 1, `"cols":120`)
	wsRead(t, ws, 1, "enabled")
	if err := c.send(9, 2, nil); err != nil {
		t.Fatal(err)
	}
	requireClosed(t, ws, 1011)
	ws, _ = attachMock(t, srv, l, false, true)
	m.change(coreEvent{Type: "lost", Terminal: "t1"})
	requireClosed(t, ws, 1011)
}

func TestSlowBrowserReleasesAttach(t *testing.T) {
	_, l, _, srv := testBridge(t)
	_, slow := attachMock(t, srv, l, true, true)
	fast, other := attachMock(t, srv, l, true, true)
	payload := make([]byte, 64<<10)
	start := time.Now()
	for i := 0; i < 256; i++ {
		if err := slow.send(9, 0, payload); err != nil {
			t.Fatal(err)
		}
		slow.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		f, err := slow.read()
		if err != nil {
			if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
				t.Fatal(err)
			}
			sendWS(t, fast, 2, "ok")
			if string(mockFrame(t, other, 9, 0)) != "ok" {
				t.Fatal("other viewer blocked")
			}
			slow.SetReadDeadline(time.Now().Add(7 * time.Second))
			if f, err = slow.read(); err == nil {
				t.Fatalf("credit for stalled write: %+v", f)
			} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("attach not released")
			}
			if elapsed := time.Since(start); elapsed < 5*time.Second || elapsed > 8*time.Second {
				t.Fatalf("release after %s", elapsed)
			}
			return
		}
		if f.kind != coreCredit || binary.LittleEndian.Uint32(f.data) != uint32(len(payload)) {
			t.Fatal(f)
		}
	}
	t.Fatal("browser did not stall")
}

func TestStreamCloseChecksTerminal(t *testing.T) {
	live := terminal("t1", "/tmp")
	m, l, c := startMock(t, live)
	var checks atomic.Int32
	respond(t, c, func(req mockRequest) any {
		if req.Method != "terminal.get" {
			t.Errorf("unexpected %s", req.Method)
		}
		if checks.Add(1) == 1 {
			return live
		}
		return params{"address": "t1", "state": "finished"}
	})
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	ws, stream := attachMock(t, srv, l, true, true)
	if err := stream.send(9, coreClose, nil); err != nil {
		t.Fatal(err)
	}
	requireClosed(t, ws, 1000)
}
