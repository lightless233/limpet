package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestMain(tests *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "worker" {
		if dir := os.Getenv("LIMPET_TEST_WORKER_HOME"); dir != "" {
			installTestWorkerScrollbackReader()
			paths := sessionPaths{
				histDir: filepath.Join(dir, "history"), socketDir: filepath.Join(dir, "workers"),
				dbPath: filepath.Join(dir, dbFilename),
			}
			if err := runWorker(os.Args[2], paths); err != nil {
				log.Fatal(err)
			}
			return
		}
	}
	os.Exit(tests.Run())
}

func testSocketHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "limpet-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func testManager(t *testing.T) *manager {
	t.Helper()
	dir := testSocketHome(t)
	t.Setenv("LIMPET_TEST_WORKER_HOME", dir)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("ENV", "")
	m := &manager{
		sessions:            make(map[string]*workerHandle),
		creating:            make(map[string]struct{}),
		pendingIDs:          make(map[string]struct{}),
		pendingWorkspaces:   make(map[string]string),
		openWorkspaces:      make(map[string]time.Time),
		registry:            make(map[string]regEntry),
		workersDir:          filepath.Join(dir, "workers"),
		store:               testStore(t, dir),
		pendingRegistrySync: make(map[string]struct{}),
		order:               normalizeSessionOrder(sessionOrder{}),
		scrollback:          defaultScrollback,
		exePath:             os.Args[0],
		launch:              launchDirect,
		reconcileWake:       make(chan struct{}, 1),
	}
	if err := os.Mkdir(m.workersDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for id := range m.sessions {
			if err := m.closeSession(id); err != nil {
				t.Errorf("清理测试会话 %s: %v", id, err)
			}
		}
	})
	return m
}

func createTestShell(m *manager, name string) (*workerHandle, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	config, err := webPreset("shell", home)
	if err != nil {
		return nil, err
	}
	return m.create(name, &config, false)
}

func TestManagerConcurrentCreateRenameAndList(t *testing.T) {
	m := testManager(t)
	first, err := createTestShell(m, "first")
	if err != nil {
		t.Fatal(err)
	}

	const name = "contended"
	ready := make(chan struct{})
	results := make(chan error, 3)
	var workers sync.WaitGroup
	for _, op := range []func() error{
		func() error { _, err := createTestShell(m, name); return err },
		func() error { _, err := createTestShell(m, name); return err },
		func() error { return m.renameSession(first.uuid, name) },
	} {
		workers.Go(func() {
			<-ready
			results <- op()
		})
	}

	workers.Go(func() {
		<-ready
		for range 20 {
			names := map[string]bool{}
			for _, item := range m.list() {
				n := item["name"].(string)
				if names[n] {
					t.Errorf("列表出现重名 %q", n)
					return
				}
				names[n] = true
			}
		}
	})
	close(ready)
	workers.Wait()
	close(results)
	var succeeded int
	for err := range results {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, errDuplicate) {
			t.Errorf("并发操作返回了非重名错误: %v", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("并发争用同一名称时成功 %d/3 次，期望 1 次", succeeded)
	}

	second, err := createTestShell(m, "second")
	if err != nil {
		t.Fatal(err)
	}
	assertOrder := func(want []string) {
		t.Helper()
		var ids []string
		for _, item := range m.list() {
			ids = append(ids, item["id"].(string))
		}
		if !reflect.DeepEqual(ids, want) {
			t.Fatalf("列表顺序 = %v，期望 %v", ids, want)
		}
	}
	items := m.list()
	previous := time.Time{}
	var insertionOrder []string
	for _, item := range items {
		h := m.get(item["id"].(string))
		if h.createdAt.Before(previous) {
			t.Fatal("未按创建时间升序排列")
		}
		previous = h.createdAt
		insertionOrder = append(insertionOrder, h.uuid)
	}
	if len(insertionOrder) < 2 || insertionOrder[0] != first.uuid || insertionOrder[len(insertionOrder)-1] != second.uuid {
		t.Fatalf("创建顺序 = %v", insertionOrder)
	}
	for range 5 {
		assertOrder(insertionOrder)
	}

	m.mu.Lock()
	for _, h := range m.sessions {
		h.createdAt = first.createdAt
	}
	m.mu.Unlock()
	slices.Sort(insertionOrder)
	assertOrder(insertionOrder)
}

func TestListProbesConcurrentlyAndKeepsOrder(t *testing.T) {
	const limit = 8
	m := testManager(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan string, 10)
	releaseAll := make(chan struct{})
	release := make(map[string]chan struct{})
	var want []string
	var probeMu sync.Mutex
	var active, peak int
	for rank, n := range []int{8, 9, 3, 7, 1, 5, 2, 6, 4, 10} {
		id := fmt.Sprintf("%016x", n)
		want = append(want, id)
		gate := make(chan struct{})
		release[id] = gate
		socket := testProbeSocket(t, m, id, func(req handshakeReq) handshakeAck {
			if req.Op == "probe" {
				probeMu.Lock()
				active++
				peak = max(peak, active)
				probeMu.Unlock()
				entered <- id
				select {
				case <-gate:
				case <-releaseAll:
				case <-ctx.Done():
				}
				probeMu.Lock()
				active--
				probeMu.Unlock()
			}
			return handshakeAck{Op: req.Op, UUID: id, OK: true, Busy: true}
		})
		m.sessions[id] = &workerHandle{
			uuid: id, name: id, socketPath: socket.Addr().String(), createdAt: time.Unix(1700000000+int64(rank/2), 0),
		}
	}
	done := make(chan []listedSession, 1)
	go func() { done <- m.listSessionsContext(ctx) }()
	awaitProbe := func() string {
		t.Helper()
		select {
		case id := <-entered:
			return id
		case <-ctx.Done():
			t.Fatal("等待并发探测进入受控握手超时")
			return ""
		}
	}
	started := make(map[string]bool, limit)
	for range limit {
		started[awaitProbe()] = true
	}
	// Let a later row finish while the first started row in list order is still blocked.
	for i := len(want) - 1; i >= 0; i-- {
		if started[want[i]] {
			close(release[want[i]])
			break
		}
	}
	awaitProbe()
	close(releaseAll)
	select {
	case rows := <-done:
		var got []string
		for _, row := range rows {
			got = append(got, row.ID)
			if !row.Attached {
				t.Errorf("列表在探测提交前组装: %s", row.ID)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("乱序回包后的列表 = %v，期待 %v", got, want)
		}
	case <-ctx.Done():
		t.Fatal("等待列表返回超时")
	}
	probeMu.Lock()
	gotPeak := peak
	probeMu.Unlock()
	if gotPeak != limit {
		t.Fatalf("%d 台 worker 的探测峰值并发 = %d，期待 %d", len(want), gotPeak, limit)
	}
}

func TestWorkerProbeCancellationThroughEntryPoints(t *testing.T) {
	for _, stage := range []string{"discover", "draining", "live", "watch-draining"} {
		t.Run(stage, func(t *testing.T) {
			m := testManager(t)
			id := newID()
			path := filepath.Join(m.workersDir, id+".sock")
			switch stage {
			case "draining", "watch-draining":
				now := time.Now()
				m.registry[id] = regEntry{Name: id, CreatedAt: now, EndedAt: &now}
				m.drainingSockets = map[string]string{id: path}
			case "live":
				now := time.Now()
				m.registry[id] = regEntry{Name: id, CreatedAt: now}
				m.sessions[id] = &workerHandle{uuid: id, name: id, socketPath: path, createdAt: now}
			}
			wantEntry, wantRegistered := m.registry[id]
			wantHandle, wantDraining := m.sessions[id], m.drainingSockets[id]
			listener, err := listenWorker(path)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			_ = listener.SetDeadline(time.Now().Add(3 * time.Second))
			started, peerDone := make(chan error, 1), make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					started <- err
					return
				}
				defer conn.Close()
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				kind, body, err := readFrame(conn)
				var req handshakeReq
				if err != nil || kind != ftHandshake || json.Unmarshal(body, &req) != nil || req.Op != "probe" || req.UUID != id {
					started <- fmt.Errorf("探测握手 = %v %q: %v", kind, body, err)
					return
				}
				started <- nil
				// An EOF before the server's two-second read timeout proves cancellation closed the socket.
				_, err = conn.Read(make([]byte, 1))
				peerDone <- err
			}()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			if stage == "watch-draining" {
				go func() {
					defer close(done)
					m.watchWorkers(ctx, time.Millisecond)
				}()
			} else {
				handler := m.handler()
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(done)
					handler.ServeHTTP(w, r)
				}))
				defer server.Close()
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/term", nil)
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					if res, err := server.Client().Do(req); err == nil {
						_ = res.Body.Close()
					}
				}()
			}
			if err := <-started; err != nil {
				t.Fatal(err)
			}
			cancel()
			if err := <-peerDone; !errors.Is(err, io.EOF) {
				t.Fatalf("取消未关闭在途探测 socket: %v", err)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("取消后入口未返回")
			}
			m.mu.Lock()
			entry, registered := m.registry[id]
			handle, draining := m.sessions[id], m.drainingSockets[id]
			m.mu.Unlock()
			if entry != wantEntry || registered != wantRegistered || handle != wantHandle || draining != wantDraining {
				t.Fatal("取消的探测变更了会话或注册表")
			}
			if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSocket == 0 {
				t.Fatalf("取消后 worker socket 未保留: %v", err)
			}
		})
	}
}

func TestDropStalePreservesUnrelatedProcess(t *testing.T) {
	m := testManager(t)
	cmd := exec.Command("sleep", "15")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	const id = "0123456789abcdef"
	path := filepath.Join(m.workersDir, id+".sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	defer l.Close()
	if err := l.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	peer := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			if kind, _, readErr := readFrame(c); readErr != nil || kind != ftHandshake {
				err = fmt.Errorf("probe frame = %v, err=%v", kind, readErr)
			} else {
				err = writeJSONFrame(c, ftHandshakeAck, handshakeAck{Op: "probe", UUID: id, OK: true, PID: cmd.Process.Pid})
			}
		}
		peer <- err
	}()
	m.recoverWorkers()
	if err := <-peer; err != nil {
		t.Fatal(err)
	}
	if m.get(id) == nil {
		t.Fatal("未从握手恢复测试会话")
	}
	_ = l.Close()
	if list := m.list(); len(list) != 0 {
		t.Fatalf("失效 socket 仍在列表: %v", list)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("失效 socket 未被删除，stat=%v", err)
	}
	select {
	case err := <-exited:
		t.Fatalf("与会话无关的进程被终止: %v", err)
	case <-time.After(100 * time.Millisecond):
		if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
			t.Errorf("无关进程无法探测: %v", err)
		}
	}
}

func TestCreateReconciliation(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			m := testManager(t)
			m.exePath = "/bin/true" // Only the Unix socket protocol is substituted below.
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() { result <- requestTerm(m, `{"name":"registration-cutpoint"}`) }()
			var id string
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				files, err := filepath.Glob(filepath.Join(m.workersDir, "*.launch.json"))
				if err != nil {
					t.Fatal(err)
				}
				if len(files) == 1 {
					id = strings.TrimSuffix(filepath.Base(files[0]), ".launch.json")
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if id == "" {
				t.Fatal("未观察到 Web worker 启动登记")
			}
			var probes atomic.Int32
			socket := testProbeSocket(t, m, id, func(req handshakeReq) handshakeAck {
				ack := handshakeAck{Op: req.Op, UUID: id, OK: true, CreatedAt: time.Now().UnixMilli()}
				if req.Op == "probe" {
					n := probes.Add(1)
					if !legacy {
						ready := n == 1
						ack.Ready = &ready
					} else if n >= 2 {
						ack.StatusSeq = uint64(n)
						ack.Status = &harnessStatus{State: "idle"}
					}
				}
				return ack
			})
			sub, _ := m.subscribeEvents()
			defer m.unsubscribeEvents(sub)
			select {
			case res := <-result:
				if !legacy {
					if res.Code != http.StatusInternalServerError || !strings.Contains(res.Body.String(), "登记对账期间结束") {
						t.Fatalf("就绪后结束的会话返回了不可接入 ID: %d %s", res.Code, res.Body)
					}
				} else if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), id) {
					t.Fatalf("旧 worker 创建失败: %d %s", res.Code, res.Body)
				}
			case <-time.After(6 * time.Second):
				t.Fatal("Web create 未完成")
			}
			path := filepath.Join(m.workersDir, id+".sock")
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("登记对账提前移除了 Worker 所有的 socket: %v", err)
			}
			select {
			case event := <-sub.queue:
				if event.ID != id || !legacy && event.Type != "session_ended" ||
					legacy && (event.Type != "status" || event.StatusSeq != 2) {
					t.Fatalf("登记切点事件错误: %+v", event)
				}
			default:
				t.Fatal("登记对账没有通知订阅者")
			}
			socket.Close()
			if legacy {
				m.listSessions()
			}
		})
	}
}

func runTestWorkerWatch(t *testing.T, m *manager) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.watchWorkers(ctx, 20*time.Millisecond)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func waitForEndEvent(t *testing.T, sub *eventSubscriber, id string) {
	t.Helper()
	select {
	case event := <-sub.queue:
		if event.Type != "session_ended" || event.ID != id {
			t.Fatalf("错误的结束事件: %+v", event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("没有收到单次逻辑结束")
	}
}

func TestDrainClose(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry=%t", retry), func(t *testing.T) {
			m := testManager(t)
			id := newID()
			var stopping atomic.Bool
			kills := make(chan struct{}, 2)
			socket := testProbeSocket(t, m, id, func(req handshakeReq) handshakeAck {
				if req.Op == "kill" {
					stopping.Store(true)
					kills <- struct{}{}
				}
				ready := !stopping.Load()
				return handshakeAck{Op: req.Op, UUID: id, OK: true, Ready: &ready}
			})
			if _, err := m.discover(id, "slow-finish", false); err != nil {
				t.Fatal(err)
			}
			sub, _ := m.subscribeEvents()
			defer m.unsubscribeEvents(sub)
			runTestWorkerWatch(t, m)

			closeAsync := func() <-chan *httptest.ResponseRecorder {
				result := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					w := httptest.NewRecorder()
					m.handler().ServeHTTP(w, httptest.NewRequest("POST", "/api/term/"+id+"/close", nil))
					result <- w
				}()
				select {
				case <-kills:
				case <-time.After(2 * time.Second):
					t.Fatal("关闭 API 没有请求 worker")
				}
				return result
			}
			first := closeAsync()
			waitForEndEvent(t, sub, id)
			path := filepath.Join(m.workersDir, id+".sock")
			if _, err := os.Stat(path); err != nil || m.get(id) != nil {
				t.Fatalf("逻辑结束必须保留收尾 socket，且普通接入拒绝复活: %v", err)
			}
			testControl(t, m, controlRequest{Op: "ended", UUID: id})
			testControl(t, m, controlRequest{Op: "status", UUID: id, statusSnapshot: statusSnapshot{StatusSeq: 42}})
			result := first
			if retry {
				select {
				case w := <-first:
					if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "内完成关闭") {
						t.Fatalf("收尾未完成应返回 503: %d %s", w.Code, w.Body)
					}
				case <-time.After(9 * time.Second):
					t.Fatal("没有按关闭预算返回 503")
				}
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("关闭超时丢失 socket: %v", err)
				}
				result = closeAsync()
			}
			select {
			case w := <-result:
				t.Fatalf("worker 自撤前返回关闭结果: %d %s", w.Code, w.Body)
			case <-time.After(80 * time.Millisecond):
			}
			if err := socket.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case w := <-result:
				if w.Code != http.StatusOK {
					t.Fatalf("worker 自撤后关闭失败: %d %s", w.Code, w.Body)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("worker 自撤后关闭 API 未完成")
			}
			m.mu.Lock()
			_, draining := m.drainingSockets[id]
			m.mu.Unlock()
			if len(sub.queue) != 0 || draining {
				t.Fatal("重复广播结束或遗留 draining 记录")
			}
		})
	}
}

func TestDrainCrash(t *testing.T) {
	if path := os.Getenv("LIMPET_TEST_DRAIN_SOCKET"); path != "" {
		socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		id := strings.TrimSuffix(filepath.Base(path), ".sock")
		serveProbeFixture(socket, func(req handshakeReq) handshakeAck {
			ready := false
			return handshakeAck{Op: req.Op, UUID: id, OK: true, Ready: &ready}
		})
		return
	}
	for _, scan := range []bool{false, true} {
		t.Run(fmt.Sprintf("scan=%t", scan), func(t *testing.T) {
			m := testManager(t)
			id := newID()
			path := filepath.Join(m.workersDir, id+".sock")
			cmd := exec.Command(os.Args[0], "-test.run=^TestDrainCrash$")
			cmd.Env = append(os.Environ(), "LIMPET_TEST_DRAIN_SOCKET="+path)
			cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			deadline := time.Now().Add(3 * time.Second)
			for {
				ack, err := probeWorker(path, id)
				if err == nil && ack.endingFor(id) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("收尾 worker 未出现: %+v, %v", ack, err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			h := &workerHandle{uuid: id, socketPath: path}
			m.sessions[id] = h
			m.registry[id] = regEntry{Name: id, CreatedAt: time.Now()}
			if err := upsertSession(m.store.db, id, m.registry[id]); err != nil {
				t.Fatal(err)
			}
			sub, _ := m.subscribeEvents()
			m.reconcileWorkersContext(t.Context())
			waitForEndEvent(t, sub, id)
			m.unsubscribeEvents(sub)
			if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil || !cmd.ProcessState.Sys().(syscall.WaitStatus).Signaled() {
				t.Fatalf("worker 没有被强杀: %v", err)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("强杀 fixture 未留下 socket: %v", err)
			}
			if scan {
				t.Setenv("LIMPET_HOME", filepath.Dir(m.workersDir))
				if err := m.close(); err != nil {
					t.Fatal(err)
				}
				restarted, err := newManager(launchDirect)
				if err != nil {
					t.Fatal(err)
				}
				defer restarted.close()
				if restarted.get(id) != nil || len(restarted.drainingSockets) != 0 || restarted.registry[id].EndedAt == nil {
					t.Fatal("启动扫描未清理残留、缺少已落库结束时间或复活已结束会话")
				}
			} else {
				runTestWorkerWatch(t, m)
				waitWorkerSocketGone(t, path, 2*time.Second)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) ||
				m.get(id) != nil || len(sub.queue) != 0 {
				t.Fatalf("强杀后 socket 残留、会话复活或重复广播: %v", err)
			}
		})
	}
}

func TestReconcileClear(t *testing.T) {
	m := testManager(t)
	id := newID()
	var seq atomic.Uint64
	seq.Store(1)
	testProbeSocket(t, m, id, func(req handshakeReq) handshakeAck {
		ack := handshakeAck{Op: req.Op, UUID: id, OK: true}
		if req.Op == "probe" {
			ack.StatusSeq = seq.Load()
			if ack.StatusSeq == 1 {
				ack.Status, ack.AttentionSeq = &harnessStatus{State: "done"}, 1
			}
		}
		return ack
	})
	h, err := m.discover(id, "lost-clear", false)
	if err != nil {
		t.Fatal(err)
	}
	seq.Store(2) // No control push for the last clear.
	runTestWorkerWatch(t, m)
	deadline := time.Now().Add(time.Second)
	for {
		m.mu.Lock()
		got := h.statusSnapshot
		m.mu.Unlock()
		if got.StatusSeq == 2 && got.Status == nil && got.AttentionSeq == 0 && !m.needsReconcile() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("无订阅者时巡检未补齐最后一条 clear: %+v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRegistryReconcileWritesLatestState(t *testing.T) {
	m := testManager(t)
	id := newID()
	h := &workerHandle{uuid: id}
	m.sessions[id] = h
	m.registry[id] = regEntry{Name: "original", CreatedAt: time.Now()}
	if err := upsertSession(m.store.db, id, m.registry[id]); err != nil {
		t.Fatal(err)
	}
	if _, err := m.store.db.Exec(`CREATE TRIGGER fail_registry BEFORE UPDATE ON sessions
		BEGIN SELECT RAISE(ABORT, 'fixture registry failure'); END`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"new", "latest"} {
		w := httptest.NewRecorder()
		m.handler().ServeHTTP(w, httptest.NewRequest("POST", "/api/term/"+id+"/rename", strings.NewReader(fmt.Sprintf(`{"name":%q}`, name))))
		if w.Code != http.StatusOK {
			t.Fatalf("rename lost existing HTTP behavior: %d %s", w.Code, w.Body)
		}
	}
	m.mu.Lock()
	m.markEnded(id, h)
	ended := m.registry[id].EndedAt
	m.mu.Unlock()
	if ended == nil || m.get(id) != nil || !m.needsReconcile() {
		t.Fatal("logical end or pending reconciliation was lost")
	}
	if reg, err := queryRegistry(t.Context(), m.store.db); err != nil || reg[id].Name != "original" || reg[id].EndedAt != nil {
		t.Fatalf("failed write changed database: %v %v", reg, err)
	}
	if _, err := m.store.db.Exec("DROP TRIGGER fail_registry"); err != nil {
		t.Fatal(err)
	}
	runTestWorkerWatch(t, m)
	deadline := time.Now().Add(2 * time.Second)
	for {
		reg, err := queryRegistry(t.Context(), m.store.db)
		if err != nil {
			t.Fatal(err)
		}
		if reg[id].Name == "latest" && reg[id].EndedAt != nil && reg[id].EndedAt.Equal(*ended) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("reconciliation did not persist latest complete entry: %+v", reg[id])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestServerDrainsInFlightWrite(t *testing.T) {
	if os.Getenv("LIMPET_TEST_DRAIN_HTTP") == "1" {
		if err := runServer(); err != nil {
			t.Fatal(err)
		}
		return
	}
	base := testSocketHome(t)
	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := reservation.Addr().String()
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestServerDrainsInFlightWrite$")
	cmd.Env = append(os.Environ(), "LIMPET_HOME="+base, "LIMPET_ADDR="+addr, "LIMPET_WORKER_LAUNCH=direct", "LIMPET_TEST_DRAIN_HTTP=1")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(12 * time.Second):
			t.Error("test server did not exit on SIGTERM")
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	var c net.Conn
	for {
		c, err = net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(4 * time.Second))
	const body = `{"scrollback":678}`
	if _, err := fmt.Fprintf(c, "PUT /api/settings HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nExpect: 100-continue\r\nConnection: close\r\n\r\n", addr, len(body)); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	interim, err := http.ReadResponse(r, nil)
	if err != nil || interim.StatusCode != http.StatusContinue {
		t.Fatalf("handler did not start reading the request: %v %v", interim, err)
	}
	_ = interim.Body.Close()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitWorkerSocketGone(t, filepath.Join(base, "server.sock"), 2*time.Second)
	if _, err := c.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	reply, err := http.ReadResponse(r, nil)
	if err != nil || reply.StatusCode != http.StatusOK {
		t.Fatalf("in-flight write did not finish: %v %v", reply, err)
	}
	_ = reply.Body.Close()
	select {
	case err := <-done:
		done <- err
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("server did not finish draining")
	}
	if got, err := readScrollback(filepath.Join(base, dbFilename)); err != nil || got != 678 {
		t.Fatalf("write was not persisted through shutdown: %d %v", got, err)
	}
}
