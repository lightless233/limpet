package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

type mockRequest struct {
	ID     uint64
	Method string
	Params struct {
		Terminal                        string
		Labels                          map[string]string
		Argv                            []string
		Keep, Framed, Resumed, Observe  bool
		Generation, History, Cols, Rows int
		All                             bool
		NoParent                        bool `json:"no_parent"`
		ResizeNotifications             bool `json:"resize_notifications"`
	}
}

func mockListener(t *testing.T) *net.UnixListener {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	t.Setenv("LIMPET_HERDR_SOCKET", path)
	return l
}

func acceptCore(t *testing.T, l *net.UnixListener) *coreConn {
	t.Helper()
	l.SetDeadline(time.Now().Add(4 * time.Second))
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	c := &coreConn{Conn: conn, reader: bufio.NewReader(conn)}
	line, err := c.reader.ReadBytes('\n')
	var req mockRequest
	if err != nil || json.Unmarshal(line, &req) != nil || req.Method != "hello" || req.Params.Generation != 1 || !req.Params.Framed {
		t.Fatalf("hello %s %v", line, err)
	}
	if _, err = io.WriteString(conn, "{\"id\":1,\"result\":{\"framed\":true,\"generation\":1}}\n"); err != nil {
		t.Fatal(err)
	}
	return c
}

func mockFrame(t *testing.T, c *coreConn, ch uint32, k byte) []byte {
	t.Helper()
	f, err := c.read()
	if err != nil || f.channel != ch || f.kind != k {
		t.Fatalf("frame %d/%d want %d/%d: %v", f.channel, f.kind, ch, k, err)
	}
	return f.data
}

func mockRPC(t *testing.T, c *coreConn, method string) mockRequest {
	t.Helper()
	var r mockRequest
	b := mockFrame(t, c, 0, 0)
	if json.Unmarshal(b, &r) != nil || method != "" && r.Method != method {
		t.Fatalf("want %s got %s", method, b)
	}
	return r
}

func answer(t *testing.T, c *coreConn, r mockRequest, result any) {
	t.Helper()
	b, err := json.Marshal(params{"id": r.ID, "result": result})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.send(0, 0, b); err != nil {
		t.Fatal(err)
	}
}

func notifyCore(t *testing.T, c *coreConn, data string) {
	t.Helper()
	if err := c.send(7, 0, []byte(data)); err != nil {
		t.Fatal(err)
	}
	if b := mockFrame(t, c, 7, 1); len(b) != 4 || int(binary.LittleEndian.Uint32(b)) != len(data) {
		t.Fatalf("credit %x", b)
	}
}

type watchProbe chan any

func (p watchProbe) snapshot(c *coreClient, s coreSnapshot) { p <- c; p <- s }

func (p watchProbe) offline() { p <- nil }

func (p watchProbe) change(e coreEvent) { p <- e }

func (p watchProbe) next(t *testing.T) any {
	select {
	case item := <-p:
		return item
	case <-time.After(3 * time.Second):
		t.Fatal("missing subscription update")
	}
	return nil
}

func TestCoreSubscription(t *testing.T) {
	l := mockListener(t)
	p := make(watchProbe, 10)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go supervise(ctx, coreSocket(), p)
	subscribe := func(id string) (*coreConn, *coreClient) {
		c := acceptCore(t, l)
		answer(t, c, mockRPC(t, c, "events.subscribe"), params{"channel": 7, "terminals": []params{{"address": id, "state": "live"}}})
		client := p.next(t).(*coreClient)
		if s := p.next(t).(coreSnapshot); s.Terminals[0].Address != id {
			t.Fatal(s)
		}
		return c, client
	}
	c, client := subscribe("t1")
	done := make(chan bool, 2)
	for _, id := range []string{"t1", "t2"} {
		go func() { term, err := client.get(ctx, id); done <- err == nil && term.Address == id }()
	}
	a, b := mockRPC(t, c, "terminal.get"), mockRPC(t, c, "terminal.get")
	answer(t, c, b, params{"address": b.Params.Terminal})
	notifyCore(t, c, `{"method":"event","params":{"type":"created","seq":1,"terminal":"remote/t2"}}
{"method":"event","params":{"type":"title","seq":2,"terminal":"t1"}}
{"method":"missed","params":{}}
{"method":"event","params":{"type":"removed","seq":4,"terminal":"t1"}}
{"method":"snapshot","params":{"seq":5,"term`)
	notifyCore(t, c, "inals\":[]}}\n")
	answer(t, c, a, params{"address": a.Params.Terminal})
	if !<-done || !<-done {
		t.Fatal("crossed replies")
	}
	if p.next(t).(coreEvent).Type != "title" || p.next(t) != client || p.next(t).(coreSnapshot).Seq != 5 {
		t.Fatal("missed reconciliation")
	}
	c.Close()
	if p.next(t) != nil {
		t.Fatal("not offline")
	}
	subscribe("t3")
}

func TestCoreFrameLayout(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go (&coreConn{Conn: a}).send(0x12345678, 6, []byte("ab"))
	var buf [11]byte
	if _, err := io.ReadFull(b, buf[:]); err != nil || buf != [11]byte{0x78, 0x56, 0x34, 0x12, 6, 2, 0, 0, 0, 'a', 'b'} {
		t.Fatalf("%x %v", buf, err)
	}
}
