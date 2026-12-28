package main

import (
	"context"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	eventQueueSize = 64
)

type eventStatus struct {
	ConversationID string         `json:"conversationId,omitempty"`
	ForkAncestors  []string       `json:"forkAncestors,omitempty"`
	Cwd            string         `json:"cwd"`
	Cmd            string         `json:"cmd"`
	Workspace      string         `json:"workspace"`
	SeenSeq        uint64         `json:"seenSeq"`
	Parent         string         `json:"parent,omitempty"`
	Harness        string         `json:"harness"`
	Status         *harnessStatus `json:"status"`
	StatusSeq      uint64         `json:"statusSeq"`
	AttentionSeq   uint64         `json:"attentionSeq"`
}

type eventItem struct {
	ID string `json:"id"`
	eventStatus
}

type sessionEvent struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
	*eventStatus
}

type eventsSnapshot struct {
	Type  string      `json:"type"`
	Items []eventItem `json:"items"`
}

type eventSubscriber struct {
	queue   chan any
	dropped chan struct{}
}

func backendMessage(available bool) params {
	msg := params{"type": "backend", "available": available}
	if !available {
		msg["error"] = errOffline.Error()
	}
	return msg
}

func (m *manager) snapshotLocked() eventsSnapshot {
	snapshot := eventsSnapshot{Type: "snapshot", Items: make([]eventItem, 0, len(m.sessions))}
	for id, s := range m.sessions {
		snapshot.Items = append(snapshot.Items, eventItem{id, s.view.eventStatus})
	}
	return snapshot
}

// 同一把锁覆盖首帧和增量入队。
func (m *manager) subscribeEvents() *eventSubscriber {
	sub := &eventSubscriber{queue: make(chan any, eventQueueSize), dropped: make(chan struct{})}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.eventSubscribers[sub] = struct{}{}
	sub.queue <- backendMessage(m.client != nil)
	if m.client != nil {
		sub.queue <- m.snapshotLocked()
	}
	return sub
}

func (m *manager) unsubscribeEvents(sub *eventSubscriber) {
	m.mu.Lock()
	delete(m.eventSubscribers, sub)
	m.mu.Unlock()
}

func (m *manager) broadcastEvent(event any) {
	for sub := range m.eventSubscribers {
		select {
		case sub.queue <- event:
		default:
			delete(m.eventSubscribers, sub)
			close(sub.dropped)
		}
	}
}

func (m *manager) handleEvents(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1024)
	sub := m.subscribeEvents()
	defer m.unsubscribeEvents(sub)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var lastRead atomic.Pointer[time.Time]
	started := time.Now()
	lastRead.Store(&started)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
			now := time.Now()
			lastRead.Store(&now)
		}
	}()
	write := func(message any) bool {
		ctx, cancel := context.WithTimeout(ctx, frameBudget)
		defer cancel()
		if err := wsjson.Write(ctx, conn, message); err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				log.Printf("会话事件流写入超时: %v", err)
			}
			return false
		}
		return true
	}

	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	watchdog := time.NewTimer(pingTimeout)
	defer watchdog.Stop()
	for {
		select {
		case <-sub.dropped:
			_ = conn.Close(4001, "too slow")
			return
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-readDone:
			return
		case <-sub.dropped:
			_ = conn.Close(4001, "too slow")
			return
		case event := <-sub.queue:
			if !write(event) {
				return
			}
		case <-ping.C:
			if !write(sessionEvent{Type: "ping"}) {
				return
			}
		case <-watchdog.C:
			remaining := pingTimeout - time.Since(*lastRead.Load())
			if remaining <= 0 {
				_ = conn.Close(4002, "heartbeat timeout")
				return
			}
			watchdog.Reset(remaining)
		}
	}
}
