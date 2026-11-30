package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestEventsStream(t *testing.T) {
	m := testManager(t)
	id := newID()
	sock := testProbeSocket(t, m, id, func(req handshakeReq) handshakeAck {
		return handshakeAck{UUID: id, OK: true, Op: req.Op}
	})
	if reply := testControl(t, m, controlRequest{Op: "register", UUID: id}); reply.Error != "" {
		t.Fatal(reply.Error)
	}
	status := controlRequest{Op: "status", UUID: id, statusSnapshot: statusSnapshot{
		Harness: "codex", Status: &harnessStatus{State: "done"}, StatusSeq: 4, AttentionSeq: 1,
	}}
	for _, op := range []string{"status", "ended"} {
		if reply := testControl(t, m, controlRequest{Op: op, UUID: "bad-id"}); reply.Error == "" {
			t.Fatalf("控制通道接受了非法 ID: %s", op)
		}
	}
	if reply := testControl(t, m, status); reply.Error != "" {
		t.Fatal(reply.Error)
	}
	server := httptest.NewServer(m.handler())
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/ws/events"
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	headers := http.Header{"Origin": []string{"https://foreign.invalid"}}
	if c, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: headers}); err == nil {
		c.CloseNow()
		t.Fatal("跨源订阅成功")
	} else if res == nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("跨源订阅返回 %v: %v", res, err)
	}
	headers.Set("Origin", server.URL)
	c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	for {
		m.mu.Lock()
		subscribed := len(m.eventSubscribers) == 1
		m.mu.Unlock()
		if subscribed {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("事件流未建立切点")
		case <-time.After(time.Millisecond):
		}
	}
	// These updates can arrive before the first WS frame is read.
	status.StatusSeq = 3
	status.Status = &harnessStatus{State: "working"}
	testControl(t, m, status)
	status.statusSnapshot = statusSnapshot{StatusSeq: 5}
	testControl(t, m, status)
	var snapshot eventsSnapshot
	if err := wsjson.Read(ctx, c, &snapshot); err != nil || snapshot.Type != "snapshot" || len(snapshot.Items) != 1 {
		t.Fatalf("首帧 = %+v, %v", snapshot, err)
	}
	item := snapshot.Items[0]
	if item.ID != id || item.StatusSeq != 4 || item.Status == nil || item.Status.State != "done" {
		t.Fatalf("快照切点或载荷错误: %+v", item)
	}
	var raw map[string]json.RawMessage
	if err := wsjson.Read(ctx, c, &raw); err != nil || string(raw["type"]) != `"status"` ||
		string(raw["statusSeq"]) != "5" || string(raw["status"]) != "null" {
		t.Fatalf("clear 未正确推送或被旧版本覆盖: %v, %v", raw, err)
	}
	rows := m.list()
	if len(rows) != 1 || rows[0]["statusSeq"] != uint64(5) {
		t.Fatalf("HTTP 列表丢失新版本: %v", rows)
	}
	if value, exists := rows[0]["status"]; !exists || value != (*harnessStatus)(nil) {
		t.Fatalf("HTTP 列表丢失明确清空: %v", rows)
	}

	testControl(t, m, controlRequest{Op: "ended", UUID: id})
	status.StatusSeq = 6
	testControl(t, m, status)
	if err := sock.Close(); err != nil {
		t.Fatal(err)
	}
	var ended sessionEvent
	if err := wsjson.Read(ctx, c, &ended); err != nil || ended.Type != "session_ended" || ended.ID != id {
		t.Fatalf("结束事件 = %+v, %v", ended, err)
	}
	if m.get(id) != nil || len(m.list()) != 0 {
		t.Fatal("late status 复活已结束会话")
	}
}

func TestEventCutpoint(t *testing.T) {
	m := testManager(t)
	for range 20 {
		id := newID()
		h := &workerHandle{uuid: id, socketPath: filepath.Join(m.workersDir, id+".sock")}
		m.sessions[id] = h
		m.registry[id] = regEntry{Name: id, CreatedAt: time.Now()}
		start := make(chan struct{})
		var writers sync.WaitGroup
		writers.Go(func() {
			<-start
			m.mu.Lock()
			m.applyStatus(h, statusSnapshot{StatusSeq: 1})
			m.mu.Unlock()
		})
		writers.Go(func() {
			<-start
			m.mu.Lock()
			m.markEnded(id, h)
			m.mu.Unlock()
		})
		close(start)
		sub, snapshot := m.subscribeEvents()
		writers.Wait()
		m.unsubscribeEvents(sub)
		if len(snapshot.Items) > 1 || len(snapshot.Items) == 1 && snapshot.Items[0].ID != id {
			t.Fatalf("错误的切点会话: %+v", snapshot)
		}
		visible := len(snapshot.Items) == 1
		var seq uint64
		if visible {
			seq = snapshot.Items[0].StatusSeq
		}
		for len(sub.queue) > 0 {
			event := <-sub.queue
			if !visible || event.ID != id {
				t.Fatalf("结束之后收到事件: %+v", event)
			}
			switch event.Type {
			case "session_ended":
				visible = false
			case "status":
				if event.StatusSeq <= seq {
					t.Fatalf("快照和增量重复或乱序: %+v", event)
				}
				seq = event.StatusSeq
			}
		}
		if visible {
			t.Fatal("快照包含会话，增量未收到结束")
		}
	}
}

func TestEventsSlowSubscriber(t *testing.T) {
	m := testManager(t)
	id := newID()
	h := &workerHandle{uuid: id}
	m.sessions[id] = h
	slow, _ := m.subscribeEvents()
	fast, _ := m.subscribeEvents()
	defer m.unsubscribeEvents(fast)
	for i := 1; i <= eventQueueSize+2; i++ {
		m.mu.Lock()
		m.applyStatus(h, statusSnapshot{StatusSeq: uint64(i)})
		m.mu.Unlock()
		select {
		case got := <-fast.queue:
			if got.StatusSeq != uint64(i) {
				t.Fatalf("活跃订阅乱序: %+v", got)
			}
		default:
			t.Fatal("慢订阅者影响了活跃订阅")
		}
	}
	select {
	case <-slow.dropped:
	default:
		t.Fatal("队列溢出的订阅未摘除")
	}
	m.mu.Lock()
	_, stillSubscribed := m.eventSubscribers[slow]
	delete(m.sessions, id)
	m.mu.Unlock()
	if stillSubscribed {
		t.Fatal("溢出的订阅仍留在 hub")
	}
}

func TestEventStartup(t *testing.T) {
	if os.Getenv("LIMPET_TEST_EVENT_STARTUP") == "1" {
		if err := runServer(); err != nil {
			t.Fatal(err)
		}
		return
	}
	m := testManager(t)
	base := filepath.Dir(m.workersDir)
	id := newID()
	var probes atomic.Int32
	reconciled := make(chan error, 1)
	testProbeSocket(t, m, id, func(req handshakeReq) handshakeAck {
		ack := handshakeAck{UUID: id, OK: true, Op: req.Op}
		switch probes.Add(1) {
		case 1:
			ack.StatusSeq = 1
		case 2:
			_, err := cliControl(t.Context(), base, time.Second, controlRequest{Op: "status", UUID: id,
				statusSnapshot: statusSnapshot{StatusSeq: 3, Status: &harnessStatus{State: "done"}, AttentionSeq: 1},
			})
			reconciled <- err
			ack.StatusSeq = 2 // cannot roll back the status sent during the startup probe
		}
		return ack
	})
	cmd := exec.Command(os.Args[0], "-test.run=^TestEventStartup$")
	cmd.Env = append(os.Environ(), "LIMPET_TEST_EVENT_STARTUP=1", "LIMPET_HOME="+base,
		"LIMPET_ADDR=127.0.0.1:0", "LIMPET_WORKER_LAUNCH=direct")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	select {
	case err := <-reconciled:
		if err != nil {
			t.Fatalf("启动对账探测期间控制通道尚未可用: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("没有收到启动后对账")
	}
	reply, err := cliControl(t.Context(), base, controlBudget, controlRequest{Op: "list"})
	if err != nil || len(reply.Sessions) != 1 || reply.Sessions[0].StatusSeq != 3 ||
		reply.Sessions[0].Status == nil || reply.Sessions[0].Status.State != "done" {
		t.Fatalf("控制上报与启动 probe 未有序合并: %+v, %v", reply.Sessions, err)
	}
}
