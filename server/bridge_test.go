package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestHandshakeAndCrossOriginGuards(t *testing.T) {
	m := testManager(t)
	h, err := createTestShell(m, "terminal")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("worker 报文没有协议版本", func(t *testing.T) {
		conn, err := net.DialTimeout("unix", h.socketPath, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		if err := writeJSONFrame(conn, ftHandshake, map[string]string{"op": "probe", "uuid": h.uuid}); err != nil {
			t.Fatal(err)
		}
		kind, payload, err := readFrame(conn)
		if err != nil || kind != ftHandshakeAck {
			t.Fatalf("握手应答类型 = %v, err=%v", kind, err)
		}
		var ack handshakeAck
		if err := json.Unmarshal(payload, &ack); err != nil || !ack.OK || ack.Op != "probe" || ack.UUID != h.uuid {
			t.Fatalf("握手应答 = %s, err=%v", payload, err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		if _, exists := fields["proto"]; exists {
			t.Errorf("握手应答仍带 proto: %s", payload)
		}
	})

	server := httptest.NewServer(m.handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	post := func(t *testing.T, origin, name string, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/term/"+h.uuid+"/rename",
			strings.NewReader(string(mustJSON(map[string]string{"name": name}))))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("origin=%q POST 状态=%d，期望 %d", origin, res.StatusCode, want)
		}
	}
	t.Run("HTTP 同源写入与跨站拦截", func(t *testing.T) {
		post(t, server.URL, "accepted", http.StatusOK)
		post(t, "https://cross-site.invalid", "rejected", http.StatusForbidden)
		if list := m.list(); len(list) != 1 || list[0]["name"] != "accepted" {
			t.Errorf("HTTP 写入后的列表 = %v", list)
		}
	})
	t.Run("WS 同源升级与跨站拦截", func(t *testing.T) {
		url := server.URL + "/api/ws/term/" + h.uuid
		conn, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{
			HTTPHeader:      http.Header{"Origin": {"https://cross-site.invalid"}},
			CompressionMode: websocket.CompressionContextTakeover,
		})
		if conn != nil {
			conn.CloseNow()
		}
		if err == nil || res == nil || res.StatusCode != http.StatusForbidden {
			t.Fatalf("跨站 WS 响应=%v, err=%v", res, err)
		}

		conn, res, err = websocket.Dial(ctx, url, &websocket.DialOptions{
			HTTPHeader: http.Header{"Origin": {server.URL}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		if ext := res.Header.Get("Sec-WebSocket-Extensions"); ext != "" {
			t.Fatalf("未提供压缩 offer，服务端仍返回 %q", ext)
		}
		kind, body, err := conn.Read(ctx)
		if err != nil || kind != websocket.MessageText || string(body) != `{"type":"ready","cols":80,"rows":24,"fullWidth":true}` {
			t.Fatalf("同源接入的首帧 = %v %q, err=%v", kind, body, err)
		}
	})
}

func TestTerminalWSCompression(t *testing.T) {
	m := testManager(t)
	id := newID()
	path := filepath.Join(m.workersDir, id+".sock")
	m.sessions[id] = &workerHandle{uuid: id, socketPath: path}
	listener, err := listenWorker(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	attached := make(chan net.Conn, 1)
	go func() {
		c, err := listener.Accept()
		if err != nil {
			return
		}
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		kind, body, err := readFrame(c)
		var req handshakeReq
		if err != nil || kind != ftHandshake || json.Unmarshal(body, &req) != nil || req.Op != "attach" || req.UUID != id {
			_ = c.Close()
			return
		}
		if err := writeJSONFrame(c, ftHandshakeAck, handshakeAck{Op: "attach", UUID: id, OK: true}); err != nil {
			_ = c.Close()
			return
		}
		attached <- c
	}()

	server := httptest.NewServer(m.handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, res, err := websocket.Dial(ctx, server.URL+"/api/ws/term/"+id, &websocket.DialOptions{
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	var worker net.Conn
	select {
	case worker = <-attached:
		defer worker.Close()
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if ext := res.Header.Get("Sec-WebSocket-Extensions"); ext != "permessage-deflate" {
		t.Fatalf("终端协商扩展 = %q", ext)
	}
	check := func(frame frameType, payload []byte, wantKind websocket.MessageType, want []byte) {
		t.Helper()
		if err := writeFrame(worker, frame, payload); err != nil {
			t.Fatal(err)
		}
		kind, body, err := conn.Read(ctx)
		if err != nil || kind != wantKind || !bytes.Equal(body, want) {
			t.Fatalf("收到消息类型 %v、长度 %d，期待类型 %v、长度 %d 且内容一致: %v", kind, len(body), wantKind, len(want), err)
		}
	}
	check(ftReady, mustJSON(sizeMsg{Cols: 80, Rows: 24, FullWidth: true}), websocket.MessageText,
		[]byte(`{"type":"ready","cols":80,"rows":24,"fullWidth":true}`))
	output := bytes.Repeat([]byte("\x1b[1;1H\x1b[32mworking\x1b[0m"), 512)
	check(ftOutput, output, websocket.MessageBinary, output)
	check(ftOutput, output, websocket.MessageBinary, output)
	check(ftLive, nil, websocket.MessageText, []byte(`{"type":"live"}`))

	paste := bytes.Repeat([]byte("x"), wsReadLimit+1)
	if err := conn.Write(ctx, websocket.MessageBinary, paste[:wsReadLimit]); err != nil {
		t.Fatal(err)
	}
	kind, data, err := readFrame(worker)
	if err != nil || kind != ftInput || !bytes.Equal(data, paste[:wsReadLimit]) {
		t.Fatalf("解压后输入类型 %v、长度 %d，期待 %d 字节完整转发: %v", kind, len(data), wsReadLimit, err)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, paste); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusMessageTooBig {
		t.Fatalf("解压后超限的关闭状态 = %v: %v", websocket.CloseStatus(err), err)
	}
}

func TestRelayLegacyReadyAndExplicitResize(t *testing.T) {
	for _, payload := range []string{"", `{"cols":80,"rows":null}`} {
		t.Run(payload, func(t *testing.T) {
			serverEnd, worker := net.Pipe()
			defer worker.Close()
			_ = worker.SetDeadline(time.Now().Add(3 * time.Second))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err == nil {
					relay(&wsConn{c: conn}, newFrameConn(serverEnd))
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			if err := writeFrame(worker, ftReady, []byte(payload)); err != nil {
				t.Fatal(err)
			}
			kind, body, err := conn.Read(ctx)
			if err != nil || kind != websocket.MessageText || string(body) != `{"type":"ready"}` {
				t.Fatalf("旧 worker ready = %v %q, %v", kind, body, err)
			}
			for _, msg := range []string{
				`{"type":"resize","restore":true}`, `{"type":"resize","cols":null,"rows":0,"restore":true}`,
				`{"type":"resize","cols":0,"rows":20,"restore":true}`, `{"type":"resize","cols":0,"rows":0}`,
				`{"type":"resize","cols":0,"rows":0,"restore":false}`,
				`{"type":"resize","cols":0,"rows":0,"restore":true}`,
				`{"type":"resize","cols":90,"rows":30,"restore":true}`,
				`{"type":"resize","cols":0,"rows":0,"fullWidth":true,"fitCols":42,"fitRows":28,"restore":false}`,
				`{"type":"resize","cols":90,"rows":30,"immediate":true,"restore":true}`,
				`{"type":"resize","cols":120,"rows":30,"expandOnly":true,"immediate":false}`,
				`{"type":"resize","cols":0,"rows":0,"fullWidth":true,"fitCols":42,"fitRows":28,"restore":true}`,
				`{"type":"resize","cols":0,"rows":0,"fullWidth":true,"fitCols":42,"fitRows":201}`,
				`{"type":"resize","cols":0,"rows":0,"fullWidth":true,"fitCols":42}`,
				`{"type":"resize","cols":0,"rows":0,"immediate":true}`,
				`{"type":"resize","cols":0,"rows":0,"expandOnly":true}`,
				`{"type":"resize","cols":0,"rows":0,"fitCols":42}`,
				`{"type":"resize","cols":90,"rows":30,"fullWidth":true,"immediate":true}`,
				`{"type":"resize","cols":90,"rows":30,"expandOnly":true,"immediate":true}`,
				`{"type":"resize","cols":90,"rows":30,"fitRows":30}`,
				`{"type":"resize","cols":90,"rows":30,"immediate":null}`,
			} {
				if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
					t.Fatal(err)
				}
			}
			if err := conn.Write(ctx, websocket.MessageBinary, []byte("marker")); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				`{"cols":0,"rows":0}`, `{"cols":0,"rows":0}`,
				`{"cols":0,"rows":0,"restore":true}`, `{"cols":90,"rows":30}`,
				`{"cols":0,"rows":0,"fullWidth":true,"fitCols":42,"fitRows":28}`,
				`{"cols":90,"rows":30,"immediate":true}`,
				`{"cols":120,"rows":30,"expandOnly":true}`,
			} {
				frame, data, err := readFrame(worker)
				if err != nil || frame != ftResize || string(data) != want {
					t.Fatalf("转发尺寸 = %v %q, %v, want %s", frame, data, err, want)
				}
			}
			frame, data, err := readFrame(worker)
			if err != nil || frame != ftInput || string(data) != "marker" {
				t.Fatalf("清空后的下一帧 = %v %q, %v", frame, data, err)
			}
		})
	}
}

func TestRelayLiveBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		live bool
	}{{"legacy", false}, {"live", true}} {
		t.Run(tc.name, func(t *testing.T) {
			serverEnd, worker := net.Pipe()
			defer worker.Close()
			_ = worker.SetDeadline(time.Now().Add(3 * time.Second))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err == nil {
					relay(&wsConn{c: conn}, newFrameConn(serverEnd))
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			check := func(frame frameType, body string, kind websocket.MessageType, want string) {
				t.Helper()
				if err := writeFrame(worker, frame, []byte(body)); err != nil {
					t.Fatal(err)
				}
				gotKind, got, err := conn.Read(ctx)
				if err != nil || gotKind != kind || string(got) != want {
					t.Fatalf("frame %v → %v %q, %v; want %v %q", frame, gotKind, got, err, kind, want)
				}
			}
			check(ftReady, `{"cols":80,"rows":24}`, websocket.MessageText, `{"type":"ready","cols":80,"rows":24}`)
			check(ftOutput, "snapshot", websocket.MessageBinary, "snapshot")
			check(ftOutput, "\x1b]", websocket.MessageBinary, "\x1b]")
			if tc.live {
				check(ftLive, "", websocket.MessageText, `{"type":"live"}`)
			}
			check(ftOutput, "52;c;T0s=\a", websocket.MessageBinary, "52;c;T0s=\a")
			check(ftSize, `{"cols":120,"rows":30}`, websocket.MessageText, `{"type":"size","cols":120,"rows":30}`)
			for _, status := range []string{widthEnabled, widthWidest, widthExited} {
				check(ftFullWidth, `{"status":"`+status+`"}`, websocket.MessageText, `{"type":"fullWidth","status":"`+status+`"}`)
			}
		})
	}
}
