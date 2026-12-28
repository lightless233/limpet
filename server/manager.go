package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var errDuplicate = errors.New("同名会话已存在")

type liveSession struct {
	agyPID int
	term   coreTerminal
	view   sessionView
	seenMu sync.Mutex
	fgObs  uint64
}

type manager struct {
	forks             *forkSource
	mu                sync.Mutex
	socket            string
	client            *coreClient
	sessions          map[string]*liveSession
	names             map[string]string
	pendingNames      map[string]bool
	pendingWorkspaces map[string]int
	obsSeq            uint64
	version           uint64
	removedVersion    uint64
	eventSubscribers  map[*eventSubscriber]struct{}
	viewers           map[*terminalViewer]struct{}
	store             *store
	uploadDir         string
	settingsMu        sync.Mutex
	scrollback        int
	orderMu           sync.Mutex
	order             sessionOrder
}

func newManager() (_ *manager, err error) {
	base, err := limpetHome()
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(filepath.Join(base, "uploads"))
	if err != nil {
		return nil, err
	}
	m := &manager{
		forks:             newForkSource(),
		socket:            coreSocket(),
		uploadDir:         dir,
		sessions:          make(map[string]*liveSession),
		pendingNames:      make(map[string]bool),
		pendingWorkspaces: make(map[string]int),
		viewers:           make(map[*terminalViewer]struct{}),
		eventSubscribers:  make(map[*eventSubscriber]struct{}),
	}
	m.store, err = openStore(filepath.Join(base, dbFilename))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, m.close())
		}
	}()
	ctx := context.Background()
	m.names, err = m.store.loadNames()
	if err != nil {
		return nil, fmt.Errorf("读取会话名称 %s: %w", m.store.path, err)
	}
	m.scrollback, err = queryScrollback(ctx, m.store.db)
	if err != nil {
		return nil, fmt.Errorf("读取设置 %s: %w", m.store.path, err)
	}
	m.order, err = m.store.loadOrder()
	if err != nil {
		return nil, fmt.Errorf("读取会话排序 %s: %w", m.store.path, err)
	}
	return m, nil
}

func (m *manager) close() error {
	if err := m.store.db.Close(); err != nil {
		return fmt.Errorf("关闭 SQLite %s: %w", m.store.path, err)
	}
	return nil
}

func (m *manager) backend() *coreClient {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.client
}

func (m *manager) offline() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.client = nil
	m.broadcastEvent(backendMessage(false))
	for v := range m.viewers {
		v.stop(false)
	}
}

func (m *manager) snapshot(client *coreClient, snap coreSnapshot) {
	// Bound cold reads on the shared RPC/event consumer.
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	identities := make(map[string]terminalIdentity)
	for _, t := range snap.Terminals {
		if t.localLive() {
			identities[t.Address] = m.forks.resolve(ctx, t)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.client = client
	m.obsSeq++
	active := make(map[string]bool)
	for _, t := range snap.Terminals {
		if !t.localLive() {
			continue
		}
		active[t.Address] = true
		m.updateIdentityLocked(t, identities[t.Address], false).fgObs = m.obsSeq
	}
	for id := range m.sessions {
		if !active[id] {
			m.removedVersion++
			delete(m.sessions, id)
		}
	}
	for id := range m.names {
		if !active[id] {
			m.forgetNameLocked(id)
		}
	}
	for v := range m.viewers {
		if s := m.sessions[v.id]; s != nil {
			v.resize(s.term.Cols, s.term.Rows)
		} else {
			v.stop(false)
		}
	}
	m.broadcastEvent(backendMessage(true))
	m.broadcastEvent(m.snapshotLocked())
}

func (m *manager) forgetNameLocked(id string) {
	if _, ok := m.names[id]; !ok {
		return
	}
	if _, err := m.store.db.Exec("DELETE FROM session_names WHERE id=?", id); err != nil {
		log.Printf("清理名称 %s: %v", id, err)
		return
	}
	delete(m.names, id)
}

func (m *manager) change(e coreEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := e.Terminal
	s := m.sessions[id]
	switch e.Type {
	case "finished", "removed", "lost":
		ended := e.Type != "lost"
		for v := range m.viewers {
			if v.id == id {
				v.stop(ended)
			}
		}
		if ended {
			m.forgetNameLocked(id)
			if s != nil {
				m.removedVersion++
				delete(m.sessions, id)
				m.broadcastEvent(sessionEvent{Type: "session_ended", ID: id})
			}
		}
		return
	}
	var term coreTerminal
	if s != nil {
		term = s.term
	}
	var dst any = &term
	switch e.Type {
	case "created", "restarted":
		term = coreTerminal{}
	case "foreground":
		term.Foreground = coreTerminal{}.Foreground
		dst = &term.Foreground
	case "status":
		term.Status = nil
	case "labels":
		term.Labels = nil
	case "turn":
		// turn.data.state 是状态记录，不能覆盖终端生命周期 state。
		dst = &struct{ Turn *uint64 }{&term.Turn}
	case "title", "size", "keep":
	default:
		return
	}
	if err := json.Unmarshal(e.Data, dst); err != nil {
		log.Printf("herdr-core %s %s: %v", id, e.Type, err)
		return
	}
	if term.Address != id || !term.localLive() {
		return
	}
	if e.Type == "size" {
		for v := range m.viewers {
			if v.id == id {
				v.resize(term.Cols, term.Rows)
			}
		}
	}
	refresh := e.Type == "created" || e.Type == "restarted" || e.Type == "foreground" ||
		e.Type == "labels" && (s.term.Labels["herdr.session_id"] != term.Labels["herdr.session_id"] || s.term.Labels["herdr.session_app"] != term.Labels["herdr.session_app"])
	if !refresh {
		m.updateLocked(term, true)
		return
	}
	// Core events are serial. A concurrent HTTP update may have refreshed
	// other fields while the identity was being read.
	m.mu.Unlock()
	identity := m.forks.resolve(context.Background(), term)
	m.mu.Lock()
	if current := m.sessions[id]; current != nil {
		switch e.Type {
		case "foreground":
			fresh := current.term
			fresh.Foreground = term.Foreground
			term = fresh
		case "labels":
			fresh := current.term
			fresh.Labels = term.Labels
			term = fresh
		}
	}
	m.obsSeq++
	m.updateIdentityLocked(term, identity, true).fgObs = m.obsSeq
}

func (m *manager) nameTakenLocked(name, except string) bool {
	if name == "" {
		return false
	}
	if m.pendingNames[name] {
		return true
	}
	for id, s := range m.sessions {
		if id != except && s.view.Name == name {
			return true
		}
	}
	return false
}

func (m *manager) live(ctx context.Context, id string) (coreTerminal, error) {
	t, err := m.backend().get(ctx, id)
	if err == nil && !t.localLive() {
		err = errMissing
	}
	return t, err
}
