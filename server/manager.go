package main

// server 侧的会话管理：worker 进程的启停、恢复扫描、注册表与列表。
// server 自身不持有任何 PTY/网格——worker 进程才是 PTY 持有者（spec 003），
// server 死亡时 worker 孤儿化继续运行，新 server 靠扫描 + 探测握手找回。
// 多视图（spec 004）：一个 worker 可带 N 个 viewer。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

// uuidRe 稳定 ID：8 字节随机 hex。
var uuidRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

const lastActiveLayout = "2006-01-02T15:04:05.000Z"
const maxConcurrentProbes = 8

// errDuplicate 表示与活会话重名（HTTP 409）。
var (
	errDuplicate = errors.New("同名会话已存在")
	errNotFound  = errors.New("会话不存在")
	errNotReady  = errors.New("worker 尚未就绪")
)

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// workerHandle 是 server 眼中的一条活会话：一个运行中的 worker 进程。
type workerHandle struct {
	uuid       string
	name       string
	createdAt  time.Time
	lastActive time.Time // guarded by manager.mu
	pid        int       // guarded by manager.mu
	socketPath string
	logPath    string
	attached   bool
	statusSnapshot
}

type regEntry struct {
	Name      string     `json:"name"`
	CreatedAt time.Time  `json:"createdAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	Cwd       string     `json:"cwd,omitempty"`
	Cmd       string     `json:"cmd,omitempty"`
}

type manager struct {
	mu                  sync.Mutex
	sessions            map[string]*workerHandle
	creating            map[string]struct{} // worker 就绪前预占的名称
	pendingIDs          map[string]struct{} // Web create owns admission until it completes
	pendingWorkspaces   map[string]string
	openWorkspaces      map[string]time.Time
	workersDir          string // socket 与 worker 日志的所在目录（0700）
	uploadDir           string
	store               *store
	registry            map[string]regEntry
	pendingRegistrySync map[string]struct{}
	exePath             string
	launch              launchMode // worker 启动方式（spec 005，见 launch.go）

	drainingSockets  map[string]string
	eventSubscribers map[*eventSubscriber]struct{}
	reconcileWake    chan struct{}

	settingsMu sync.Mutex // serializes persistence and broadcast
	scrollback int        // guarded by mu

	orderMu sync.Mutex // serializes order persistence and publication
	order   sessionOrder
}

func newManager(launch launchMode) (_ *manager, err error) {
	base, err := limpetHome()
	if err != nil {
		return nil, err
	}
	uploadDir, err := filepath.Abs(filepath.Join(base, "uploads"))
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	m := &manager{
		sessions:            map[string]*workerHandle{},
		creating:            map[string]struct{}{},
		pendingIDs:          map[string]struct{}{},
		pendingWorkspaces:   map[string]string{},
		workersDir:          filepath.Join(base, "workers"),
		uploadDir:           uploadDir,
		pendingRegistrySync: make(map[string]struct{}),
		exePath:             exe,
		launch:              launch,
		reconcileWake:       make(chan struct{}, 1),
	}
	// history/ 目录不再在启动路径创建（spec 011）：它由录制写盘路径按需创建，
	// 目录异常只降级录制，不阻断服务启动。
	if err := os.MkdirAll(m.workersDir, 0o700); err != nil {
		return nil, err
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
	m.registry, err = queryRegistry(ctx, m.store.db)
	if err != nil {
		return nil, fmt.Errorf("读取会话注册表 %s: %w", m.store.path, err)
	}
	m.scrollback, err = queryScrollback(ctx, m.store.db)
	if err != nil {
		return nil, fmt.Errorf("读取设置 %s: %w", m.store.path, err)
	}
	m.order, err = m.store.loadOrder()
	if err != nil {
		return nil, fmt.Errorf("读取会话排序 %s: %w", m.store.path, err)
	}
	m.openWorkspaces, err = m.store.loadOpenWorkspaces()
	if err != nil {
		return nil, fmt.Errorf("读取常驻工作区 %s: %w", m.store.path, err)
	}
	m.recoverWorkers()
	return m, nil
}

func (m *manager) close() error {
	if err := m.store.db.Close(); err != nil {
		return fmt.Errorf("关闭 SQLite %s: %w", m.store.path, err)
	}
	return nil
}

func atomicWrite(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(data)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (m *manager) registryEndLocked(id string) {
	if e, ok := m.registry[id]; ok && e.EndedAt == nil {
		now := time.Now()
		e.EndedAt = &now
		m.registry[id] = e
		m.syncRegistryEntryLocked(id)
	}
}

// Caller holds m.mu, so a retry cannot overwrite a newer rename or end.
func (m *manager) syncRegistryEntryLocked(id string) {
	if err := upsertSession(m.store.db, id, m.registry[id]); err != nil {
		log.Printf("写入注册表 %s（待对账补写）: %v", m.store.path, err)
		if _, pending := m.pendingRegistrySync[id]; !pending {
			m.pendingRegistrySync[id] = struct{}{}
			m.wakeReconcile()
		}
		return
	}
	delete(m.pendingRegistrySync, id)
}

// recoverWorkers is startup-only. A missing socket marks a previously
// registered session ended; transient errors preserve its registration.
func (m *manager) recoverWorkers() {
	present, err := m.scanWorkersContext(context.Background(), true)
	if err != nil {
		return
	}
	for uuid, e := range m.registry {
		if e.EndedAt == nil && !present[uuid] {
			m.registryEndLocked(uuid)
		}
	}
}

func (m *manager) scanWorkers(recovering bool) (map[string]bool, error) {
	return m.scanWorkersContext(context.Background(), recovering)
}

// scanWorkersContext discovers new IDs. Already managed workers are probed by list.
func (m *manager) scanWorkersContext(ctx context.Context, recovering bool) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(m.workersDir)
	if err != nil {
		log.Printf("扫描 worker 目录失败: %v", err)
		return nil, err
	}
	present := make(map[string]bool)
	var scanErr error
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id, ok := strings.CutSuffix(e.Name(), ".sock")
		if !ok || !uuidRe.MatchString(id) || e.Type()&os.ModeSocket == 0 {
			continue
		}
		present[id] = true
		m.mu.Lock()
		_, pending := m.pendingIDs[id]
		known := m.sessions[id] != nil
		ended := m.registry[id].EndedAt != nil
		m.mu.Unlock()
		if known || pending {
			continue
		}
		if ended {
			if m.reconcileDrainingContext(ctx, id, filepath.Join(m.workersDir, e.Name())) {
				delete(present, id)
			}
			continue
		}
		_, err := m.discoverContext(ctx, id, "", recovering)
		if staleSocket(err) {
			delete(present, id)
		} else if err != nil && !recovering && !errors.Is(err, errNotFound) {
			scanErr = errors.Join(scanErr, fmt.Errorf("发现 worker %s: %w", id, err))
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return present, scanErr
}

func (m *manager) discover(id, name string, recovering bool) (*workerHandle, error) {
	return m.discoverContext(context.Background(), id, name, recovering)
}

func (m *manager) discoverContext(ctx context.Context, id, name string, recovering bool) (*workerHandle, error) {
	path := filepath.Join(m.workersDir, id+".sock")
	m.mu.Lock()
	_, pending := m.pendingIDs[id]
	ended := m.registry[id].EndedAt != nil
	m.mu.Unlock()
	if pending || ended {
		return nil, errNotFound
	}

	ack, err := probeWorkerContext(ctx, path, id)
	if cancelErr := ctx.Err(); cancelErr != nil {
		return nil, cancelErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cancelErr := ctx.Err(); cancelErr != nil {
		return nil, cancelErr
	}
	if staleSocket(err) {
		if _, pending := m.pendingIDs[id]; !pending && m.sessions[id] == nil {
			if info, statErr := os.Lstat(path); statErr == nil && info.Mode()&os.ModeSocket != 0 {
				if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					log.Printf("清理失效 worker socket %s: %v", path, removeErr)
				}
			}
		}
		return nil, err
	}
	if err != nil && !recovering {
		return nil, err
	}
	if err == nil && !ack.readyFor(id) {
		if recovering && ack.endingFor(id) {
			if _, registered := m.registry[id]; registered {
				m.registryEndLocked(id)
				m.trackDrainingLocked(id, path)
			}
		}
		return nil, fmt.Errorf("%w: probe op=%q uuid=%q ok=%t reason=%q", errNotReady, ack.Op, ack.UUID, ack.OK, ack.Reason)
	}

	reg, registered := m.registry[id]
	if _, pending := m.pendingIDs[id]; pending || reg.EndedAt != nil {
		return nil, errNotFound
	}
	if h := m.sessions[id]; h != nil {
		if err == nil {
			h.pid = ack.PID
			h.advanceActivityLocked(ack.LastActive)
			m.applyStatus(h, ack.statusSnapshot)
		}
		return h, nil
	}
	if err != nil && (!registered || reg.CreatedAt.IsZero()) {
		return nil, err
	}
	if reg.CreatedAt.IsZero() {
		reg.CreatedAt = time.Now()
		if ack.CreatedAt != 0 {
			reg.CreatedAt = time.UnixMilli(ack.CreatedAt)
		}
	}
	if reg.Name == "" {
		if !nameValid(name) {
			name = ack.Name
		}
		if !nameValid(name) {
			name = id
		}
		reg.Name = name
		base := []rune(name)
		for n := 2; m.nameTakenLocked(reg.Name, id); n++ {
			suffix := fmt.Sprintf("-%d", n)
			reg.Name = string(base[:min(len(base), 100-len(suffix))]) + suffix
		}
	}
	if err == nil {
		if reg.Cwd == "" && ack.Cwd != "" {
			reg.Cwd = ack.Cwd
		}
		if reg.Cmd == "" && ack.Cmd != "" {
			reg.Cmd = ack.Cmd
		}
	}
	if err := m.registerSessionLocked(id, reg); err != nil {
		return nil, err
	}
	h := &workerHandle{
		uuid: id, name: reg.Name, createdAt: reg.CreatedAt,
		socketPath: path, logPath: filepath.Join(m.workersDir, id+".log"),
	}
	m.sessions[id] = h
	if err == nil {
		h.pid, h.attached = ack.PID, ack.Busy
		h.advanceActivityLocked(ack.LastActive)
		m.applyStatus(h, ack.statusSnapshot)
	}
	return h, nil
}
func (m *manager) nameTakenLocked(name, exceptID string) bool {
	if _, exists := m.creating[name]; exists {
		return true
	}
	for _, h := range m.sessions {
		if h.uuid != exceptID && h.name == name {
			return true
		}
	}
	return false
}

func (m *manager) get(id string) *workerHandle {
	m.mu.Lock()
	h := m.sessions[id]
	m.mu.Unlock()
	if h == nil && uuidRe.MatchString(id) {
		h, _ = m.discover(id, "", false)
	}
	return h
}

// create 启动 worker 进程并等它就绪（socket 可探测、自报 uuid 一致）。
// Shell 启动失败则 worker 退出、创建请求失败，不留半死会话（spec 003）。
func (m *manager) create(name string, config *webLaunchConfig, autoName bool) (*workerHandle, error) {
	id := newID()
	home, _ := os.UserHomeDir()
	key, err := normalizeWorkspaceKey(config.Cwd, home)
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = id
		if autoName {
			base := config.Cmd
			if config.Cwd != filepath.Clean(home) {
				base = filepath.Base(config.Cwd) + "-" + base
			}
			runes := []rune(strings.Map(func(r rune) rune {
				if r == ':' || r == '.' || r == '/' || unicode.IsControl(r) {
					return '-'
				}
				return r
			}, base))
			if candidate := string(runes[:min(len(runes), 96)]); nameValid(candidate) {
				name = candidate
			}
		}
	} else if !nameValid(name) {
		return nil, fmt.Errorf("名称不合法：不能包含 : 或 .，长度不超过 100 字符")
	} else {
		autoName = false
	}

	m.mu.Lock()
	if autoName {
		base := []rune(name)
		for n := 2; m.nameTakenLocked(name, ""); n++ {
			suffix := fmt.Sprintf("-%d", n)
			name = string(base[:min(len(base), 100-len(suffix))]) + suffix
		}
	} else if m.nameTakenLocked(name, "") {
		m.mu.Unlock()
		return nil, errDuplicate
	}
	m.creating[name] = struct{}{}
	m.pendingIDs[id] = struct{}{}
	m.pendingWorkspaces[id] = key
	m.mu.Unlock()
	releasePending := true
	defer func() {
		m.mu.Lock()
		delete(m.creating, name)
		delete(m.pendingWorkspaces, id)
		if releasePending {
			delete(m.pendingIDs, id)
		}
		m.mu.Unlock()
	}()

	sockPath := filepath.Join(m.workersDir, id+".sock")
	logPath := filepath.Join(m.workersDir, id+".log")
	launchPath := filepath.Join(m.workersDir, id+".launch.json")
	config.Name = name
	if err := atomicWrite(launchPath, mustJSON(config)); err != nil {
		return nil, fmt.Errorf("写入 Web 启动配置失败: %w", err)
	}
	defer func() {
		if err := os.Remove(launchPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("清理 Web 启动配置 %s 失败: %v", id, err)
		}
	}()
	killHard, err := m.spawnWorker(id, logPath)
	if err != nil {
		if m.launch == launchSystemdRun {
			stopWorkerUnit(id)
		}
		return nil, fmt.Errorf("启动 worker 失败: %w", err)
	}

	abortWorker := func() error {
		killHard()
		if err := os.Remove(sockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			releasePending = false
			return fmt.Errorf("清理 worker socket 失败: %w", err)
		}
		return nil
	}

	// 等就绪：socket 可探测且自报 uuid 一致（间隔 50ms，上限 spawnWait）。
	deadline := time.Now().Add(spawnWait)
	var createdAt time.Time
	var readyAck handshakeAck
	var lastProbeErr error
	for {
		if time.Now().After(deadline) {
			return nil, errors.Join(fmt.Errorf("worker %s 启动失败或在 %v 内未就绪", id, spawnWait), lastProbeErr, abortWorker())
		}
		time.Sleep(50 * time.Millisecond)
		ack, err := probeWorker(sockPath, id)
		if err == nil && ack.readyFor(id) {
			createdAt = time.UnixMilli(ack.CreatedAt)
			readyAck = ack
			break
		}
		if err == nil && ack.endingFor(id) {
			return nil, errors.Join(fmt.Errorf("worker %s 在就绪前结束", id), abortWorker())
		}
		lastProbeErr = err
		if err == nil {
			lastProbeErr = fmt.Errorf("probe op=%q uuid=%q ok=%t reason=%q", ack.Op, ack.UUID, ack.OK, ack.Reason)
		}
	}

	h := &workerHandle{
		uuid: id, name: name, createdAt: createdAt,
		socketPath: sockPath, logPath: logPath, pid: readyAck.PID, attached: readyAck.Busy,
	}
	m.mu.Lock()
	reg := regEntry{Name: name, CreatedAt: h.createdAt, Cwd: config.Cwd, Cmd: config.Cmd}
	if err := m.registerSessionLocked(id, reg); err != nil {
		m.mu.Unlock()
		if stopErr := stopWorkerAndWait(sockPath, id); stopErr != nil {
			err = errors.Join(err, stopErr, abortWorker())
		}
		return nil, err
	}
	m.sessions[id] = h
	delete(m.pendingIDs, id)
	delete(m.pendingWorkspaces, id)
	h.advanceActivityLocked(readyAck.LastActive)
	m.applyStatus(h, readyAck.statusSnapshot)
	m.mu.Unlock()
	m.reconcileWorker(h)
	m.mu.Lock()
	live := m.sessions[id] == h
	m.mu.Unlock()
	if live {
		m.syncWorkerScrollback(h, m.currentScrollback())
		m.mu.Lock()
		live = m.sessions[id] == h
		m.mu.Unlock()
	}
	if !live {
		return nil, fmt.Errorf("worker %s 在登记对账期间结束", id)
	}
	return h, nil
}

// spawnWorker 按配置的启动方式拉起 worker（见 launch.go）。
func (m *manager) spawnWorker(id, logPath string) (killHard func(), err error) {
	if m.launch == launchSystemdRun {
		return spawnWorkerSystemdRun(m.exePath, id, logPath)
	}
	return spawnWorkerDirect(m.exePath, id, logPath, nil)
}

// closeSession 等 worker 回收进程、完成通知并自行移除 socket。超时后保留会话，允许重试。
func (m *manager) closeSession(id string) error {
	if !uuidRe.MatchString(id) {
		return errNotFound
	}
	h := m.get(id)
	var path string
	if h != nil {
		path = h.socketPath
	} else {
		path = filepath.Join(m.workersDir, id+".sock")
		m.mu.Lock()
		_, pending := m.pendingIDs[id]
		ended := !pending && m.sessions[id] == nil && m.registry[id].EndedAt != nil
		var err error
		if ended {
			var info os.FileInfo
			info, err = os.Lstat(path)
			switch {
			case errors.Is(err, os.ErrNotExist):
				delete(m.drainingSockets, id)
				ended, err = false, nil
			case err == nil:
				ended = info.Mode()&os.ModeSocket != 0
			}
		}
		m.mu.Unlock()
		if err != nil {
			return fmt.Errorf("检查待关闭 worker socket %s: %w", path, err)
		}
		if !ended {
			return errNotFound
		}
	}
	if err := stopWorkerAndWait(path, id); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if h != nil {
		m.markEnded(id, h)
	}
	return m.removeDrainingLocked(id, path)
}

func stopWorkerAndWait(socketPath, id string) error {
	ack, err := killWorker(socketPath, id)
	if err != nil {
		if staleSocket(err) {
			return nil
		}
		return fmt.Errorf("请求 worker 关闭失败: %w", err)
	}
	if !ack.OK || ack.UUID != id || ack.Op != "kill" {
		return fmt.Errorf("worker 关闭握手不符（op=%q, uuid=%q, ok=%t, reason=%q）", ack.Op, ack.UUID, ack.OK, ack.Reason)
	}

	budget := killGrace + reapAfterKill + frameBudget + exitWriteBudget + time.Second
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		_, err := os.Stat(socketPath)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("检查 worker socket 失败: %w", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("worker 未在 %v 内完成关闭", budget)
}

// 只有拨号明确失败才确认 socket 已失效。握手超时或异常保留会话供下一次探测。
func staleSocket(err error) bool {
	var dialErr *net.OpError
	return errors.As(err, &dialErr) && dialErr.Op == "dial" &&
		(errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED))
}

// markEnded is the logical end cutpoint. The worker still owns its socket.
// Caller holds m.mu, also used by the event subscribers.
func (m *manager) markEnded(id string, h *workerHandle) bool {
	if h == nil || m.sessions[id] != h {
		return false
	}
	delete(m.sessions, id)
	m.registryEndLocked(id)
	m.trackDrainingLocked(id, h.socketPath)
	m.advanceWorkspaceActivityLocked(id, h.lastActive)
	m.broadcastEvent(sessionEvent{Type: "session_ended", ID: id})
	return true
}

func (h *workerHandle) advanceActivityLocked(ms int64) {
	if ms > 0 {
		if activity := time.UnixMilli(ms).UTC(); activity.After(h.lastActive) {
			h.lastActive = activity
		}
	}
}

func (m *manager) trackDrainingLocked(id, path string) {
	if m.drainingSockets == nil {
		m.drainingSockets = make(map[string]string)
	}
	m.drainingSockets[id] = path
	m.wakeReconcile()
}

func (m *manager) removeDrainingLocked(id, path string) error {
	if _, pending := m.pendingIDs[id]; pending || m.sessions[id] != nil || m.registry[id].EndedAt == nil {
		return nil
	}
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("worker socket 路径不是 socket: %s", path)
		}
		err = os.Remove(path)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("清理失效 worker socket %s: %w", path, err)
	}
	delete(m.drainingSockets, id)
	return nil
}

func (m *manager) dropStale(id string, h *workerHandle) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropStaleLocked(id, h)
}

// dropStaleLocked is only for a live handle whose socket has failed dialing.
func (m *manager) dropStaleLocked(id string, h *workerHandle) {
	if m.markEnded(id, h) {
		if err := m.removeDrainingLocked(id, h.socketPath); err != nil {
			log.Print(err)
		}
	}
}

func (m *manager) reconcileDrainingContext(ctx context.Context, id, path string) bool {
	if ctx.Err() != nil {
		return false
	}
	_, statErr := os.Lstat(path)
	stale := errors.Is(statErr, os.ErrNotExist)
	if !stale {
		_, err := probeWorkerContext(ctx, path, id)
		if ctx.Err() != nil {
			return false
		}
		stale = staleSocket(err)
		if err != nil && !stale {
			log.Printf("探测收尾中的 worker %s 失败: %v", id, err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	if _, pending := m.pendingIDs[id]; pending || m.sessions[id] != nil || m.registry[id].EndedAt == nil {
		return false
	}
	if stale {
		if err := m.removeDrainingLocked(id, path); err == nil {
			return true
		} else {
			log.Print(err)
		}
	} else if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		delete(m.drainingSockets, id)
		return true
	}
	m.trackDrainingLocked(id, path)
	return false
}

// applyStatus is the shared publishing cutpoint for probes and control messages.
// The caller holds m.mu.
func (m *manager) applyStatus(h *workerHandle, snapshot statusSnapshot) {
	if h == nil || m.sessions[h.uuid] != h || m.registry[h.uuid].EndedAt != nil ||
		snapshot.StatusSeq <= h.StatusSeq {
		return
	}
	h.statusSnapshot = snapshot
	status := eventStatus(snapshot)
	m.broadcastEvent(sessionEvent{Type: "status", ID: h.uuid, eventStatus: &status})
	if snapshot.AttentionSeq != 0 {
		m.wakeReconcile()
	}
}

func (m *manager) reconcileWorker(h *workerHandle) {
	m.reconcileWorkerContext(context.Background(), h)
}

func (m *manager) reconcileWorkerContext(ctx context.Context, h *workerHandle) {
	if ctx.Err() != nil {
		return
	}
	ack, err := probeWorkerContext(ctx, h.socketPath, h.uuid)
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	switch {
	case staleSocket(err):
		m.dropStaleLocked(h.uuid, h)
	case err != nil:
		log.Printf("对账 worker %s 失败: %v", h.uuid, err)
	case ack.endingFor(h.uuid):
		m.markEnded(h.uuid, h)
	case ack.readyFor(h.uuid):
		if m.sessions[h.uuid] == h {
			h.pid = ack.PID
			if reg := m.registry[h.uuid]; reg.Cwd == "" && ack.Cwd != "" {
				reg.Cwd = ack.Cwd
				if reg.Cmd == "" {
					reg.Cmd = ack.Cmd
				}
				if err := m.registerSessionLocked(h.uuid, reg); err != nil {
					log.Print(err)
				}
			}
			h.attached = ack.Busy
			h.advanceActivityLocked(ack.LastActive)
			m.applyStatus(h, ack.statusSnapshot)
		}
	default:
		log.Printf("对账 worker %s 握手不符: op=%q uuid=%q ok=%t reason=%q", h.uuid, ack.Op, ack.UUID, ack.OK, ack.Reason)
	}
}

func (m *manager) reconcileWorkersContext(ctx context.Context) {
	m.mu.Lock()
	for id := range m.pendingRegistrySync {
		if ctx.Err() != nil {
			m.mu.Unlock()
			return
		}
		m.syncRegistryEntryLocked(id)
	}
	workers := make([]*workerHandle, 0, len(m.sessions))
	for _, h := range m.sessions {
		workers = append(workers, h)
	}
	m.mu.Unlock()
	m.reconcileWorkerBatch(ctx, workers)
}

// reconcileWorkerBatch sorts by immutable identity fields for list assembly.
func (m *manager) reconcileWorkerBatch(ctx context.Context, workers []*workerHandle) {
	sort.Slice(workers, func(i, j int) bool {
		a, b := workers[i], workers[j]
		if a.createdAt.Equal(b.createdAt) {
			return a.uuid < b.uuid
		}
		return a.createdAt.Before(b.createdAt)
	})
	slots := make(chan struct{}, maxConcurrentProbes)
	var wg sync.WaitGroup
schedule:
	for _, h := range workers {
		select {
		case <-ctx.Done():
			break schedule
		case slots <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-slots }()
			m.reconcileWorkerContext(ctx, h)
		})
	}
	wg.Wait()
}

type listedSession struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Created    string `json:"created"`
	LastActive string `json:"lastActive,omitempty"`
	Attached   bool   `json:"attached"`
	Cwd        string `json:"cwd,omitempty"`
	Cmd        string `json:"cmd,omitempty"`
	statusSnapshot
}

// list publishes only the HTTP display fields. CLI and registry retain the launch directory.
func (m *manager) list() []map[string]any {
	return m.listContext(context.Background())
}

func (m *manager) listContext(ctx context.Context) []map[string]any {
	items := m.listSessionsContext(ctx)
	out := make([]map[string]any, 0, len(items))
	home, _ := os.UserHomeDir()
	for _, item := range items {
		row := map[string]any{
			"id": item.ID, "name": item.Name, "created": item.Created, "attached": item.Attached,
		}
		if item.LastActive != "" {
			row["lastActive"] = item.LastActive
		}
		if item.Cwd != "" {
			row["cwd"] = displayCwd(filepath.Clean(item.Cwd), home)
		}
		if item.Cmd != "" {
			row["cmd"] = filepath.Base(item.Cmd)
		}
		if item.StatusSeq > 0 {
			row["statusSeq"], row["status"] = item.StatusSeq, item.Status
		}
		if item.Harness != "" {
			row["harness"] = item.Harness
		}
		if item.AttentionSeq > 0 {
			row["attentionSeq"] = item.AttentionSeq
		}
		out = append(out, row)
	}
	return out
}

func displayCwd(cwd, home string) string {
	if home != "" {
		home = filepath.Clean(home)
		if cwd == home {
			return "~"
		}
		if suffix, ok := strings.CutPrefix(cwd, strings.TrimRight(home, "/")+"/"); ok {
			return "~/" + suffix
		}
	}
	return cwd
}

func (m *manager) workspaces() []string {
	home, _ := os.UserHomeDir()
	recent := make(map[string]time.Time)
	m.mu.Lock()
	for _, entry := range m.registry {
		if !filepath.IsAbs(entry.Cwd) {
			continue
		}
		path := filepath.Clean(entry.Cwd)
		if path == filepath.Clean(home) {
			continue
		}
		if prior, exists := recent[path]; !exists || entry.CreatedAt.After(prior) {
			recent[path] = entry.CreatedAt
		}
	}
	m.mu.Unlock()

	type workspace struct {
		path string
		used time.Time
	}
	items := make([]workspace, 0, len(recent))
	for path, used := range recent {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			items = append(items, workspace{displayCwd(path, home), used})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].used.Equal(items[j].used) {
			return items[i].path < items[j].path
		}
		return items[i].used.After(items[j].used)
	})
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.path)
	}
	return out
}

func (m *manager) listSessions() []listedSession {
	return m.listSessionsContext(context.Background())
}

func (m *manager) listSessionsContext(ctx context.Context) []listedSession {
	_, _ = m.scanWorkersContext(ctx, false)
	if ctx.Err() != nil {
		return nil
	}
	m.mu.Lock()
	workers := make([]*workerHandle, 0, len(m.sessions))
	for _, h := range m.sessions {
		workers = append(workers, h)
	}
	m.mu.Unlock()
	m.reconcileWorkerBatch(ctx, workers)

	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return nil
	}
	out := make([]listedSession, 0, len(workers))
	for _, h := range workers {
		if m.sessions[h.uuid] != h {
			continue
		}
		reg := m.registry[h.uuid]
		var lastActive string
		if !h.lastActive.IsZero() {
			lastActive = h.lastActive.Format(lastActiveLayout)
		}
		out = append(out, listedSession{
			ID: h.uuid, Name: h.name, Attached: h.attached,
			Created: h.createdAt.Format(time.RFC3339), Cwd: reg.Cwd, Cmd: reg.Cmd,
			LastActive:     lastActive,
			statusSnapshot: h.statusSnapshot,
		})
	}
	return out
}

func (m *manager) renameSession(id, name string) error {
	if m.get(id) == nil {
		return errNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.sessions[id]
	if h == nil {
		return errNotFound
	}
	if h.name == name {
		return nil
	}
	if m.nameTakenLocked(name, id) {
		return errDuplicate
	}
	h.name = name
	e, ok := m.registry[id]
	if !ok {
		e.CreatedAt = h.createdAt
	}
	e.Name = name
	m.registry[id] = e
	m.syncRegistryEntryLocked(id)
	return nil
}
