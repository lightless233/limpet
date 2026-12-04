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
	eventQueueSize    = 64
	reconcileInterval = 15 * time.Second
)

type eventStatus struct {
	Harness      string         `json:"harness"`
	Status       *harnessStatus `json:"status"`
	StatusSeq    uint64         `json:"statusSeq"`
	AttentionSeq uint64         `json:"attentionSeq"`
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
	queue   chan sessionEvent
	dropped chan struct{}
}

// subscribeEvents and broadcastEvent share m.mu with session changes, so a
// subscriber sees each change either in its snapshot or in its queue.
func (m *manager) subscribeEvents() (*eventSubscriber, eventsSnapshot) {
	sub := &eventSubscriber{queue: make(chan sessionEvent, eventQueueSize), dropped: make(chan struct{})}
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot := eventsSnapshot{Type: "snapshot", Items: make([]eventItem, 0, len(m.sessions))}
	for id, h := range m.sessions {
		snapshot.Items = append(snapshot.Items, eventItem{ID: id, eventStatus: eventStatus(h.statusSnapshot)})
	}
	if m.eventSubscribers == nil {
		m.eventSubscribers = make(map[*eventSubscriber]struct{})
	}
	m.eventSubscribers[sub] = struct{}{}
	m.wakeReconcile()
	return sub, snapshot
}

func (m *manager) unsubscribeEvents(sub *eventSubscriber) {
	m.mu.Lock()
	delete(m.eventSubscribers, sub)
	m.mu.Unlock()
}

func (m *manager) broadcastEvent(event sessionEvent) {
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
	sub, snapshot := m.subscribeEvents()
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
	if !write(snapshot) {
		return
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

func (m *manager) wakeReconcile() {
	select {
	case m.reconcileWake <- struct{}{}:
	default:
	}
}

func (m *manager) needsReconcile() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.eventSubscribers) > 0 || len(m.drainingSockets) > 0 || len(m.pendingRegistrySync) > 0 {
		return true
	}
	for _, h := range m.sessions {
		if h.AttentionSeq != 0 {
			return true
		}
	}
	return false
}

func (m *manager) watchWorkers(ctx context.Context, interval time.Duration) {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		if !m.needsReconcile() {
			select {
			case <-ctx.Done():
				return
			case <-m.reconcileWake:
				continue
			}
		}
		timer.Reset(interval)
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if !m.needsReconcile() {
			continue
		}
		m.reconcileWorkersContext(ctx)
		m.mu.Lock()
		draining := make(map[string]string, len(m.drainingSockets))
		for id, path := range m.drainingSockets {
			draining[id] = path
		}
		m.mu.Unlock()
		for id, path := range draining {
			if ctx.Err() != nil {
				return
			}
			m.reconcileDrainingContext(ctx, id, path)
		}
	}
}
