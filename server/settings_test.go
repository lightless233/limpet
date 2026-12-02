package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mitchellh.com/libghostty"
)

func putScrollback(m *manager, body string) *httptest.ResponseRecorder {
	reply := httptest.NewRecorder()
	m.handler().ServeHTTP(reply, httptest.NewRequest("PUT", "/api/settings", strings.NewReader(body)))
	return reply
}

func requireScrollbackPut(t *testing.T, m *manager, value int) settingsResult {
	t.Helper()
	reply := putScrollback(m, fmt.Sprintf(`{"scrollback":%d}`, value))
	var result settingsResult
	if err := json.Unmarshal(reply.Body.Bytes(), &result); reply.Code != 200 || err != nil || result.Scrollback != value {
		t.Fatalf("PUT %d: status=%d body=%s err=%v", value, reply.Code, reply.Body, err)
	}
	return result
}

func TestScrollbackSettingsPersistence(t *testing.T) {
	m := testManager(t)
	get := func(want int) {
		t.Helper()
		resp := httptest.NewRecorder()
		m.handler().ServeHTTP(resp, httptest.NewRequest("GET", "/api/settings", nil))
		var body scrollbackSetting
		if err := json.Unmarshal(resp.Body.Bytes(), &body); resp.Code != 200 || err != nil || body.Scrollback != want {
			t.Fatalf("GET: status=%d body=%s want=%d", resp.Code, resp.Body, want)
		}
	}
	get(defaultScrollback)
	for _, invalid := range []string{
		`{}`, `null`, `{"scrollback":null}`, `{"scrollback":true}`, `{"scrollback":"10"}`,
		`{"scrollback":1.5}`, `{"scrollback":-1}`, `{"scrollback":1000001}`, `{"scrollback":2} []`, strings.Repeat(" ", 4097),
	} {
		if resp := putScrollback(m, invalid); resp.Code != 400 {
			t.Fatalf("invalid PUT %q returned %d", invalid[:min(len(invalid), 45)], resp.Code)
		}
	}
	get(defaultScrollback)
	var keyCount int
	if err := m.store.db.QueryRow("SELECT count(*) FROM settings WHERE key='scrollback'").Scan(&keyCount); err != nil || keyCount != 0 {
		t.Fatalf("invalid PUT or GET stored scrollback: %d %v", keyCount, err)
	}

	requireScrollbackPut(t, m, 0)
	info, err := os.Stat(m.store.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("database permissions: %v %v", info, err)
	}
	if err := m.close(); err != nil {
		t.Fatal(err)
	}
	m.store = testStore(t, filepath.Dir(m.store.path))
	if lines, err := readScrollback(m.store.path); err != nil || lines != 0 {
		t.Fatalf("restart lost explicit zero: %d %v", lines, err)
	}

	if _, err := m.store.db.Exec(`CREATE TRIGGER fail_settings BEFORE INSERT ON settings
		BEGIN SELECT RAISE(ABORT, 'fixture settings failure'); END`); err != nil {
		t.Fatal(err)
	}
	if resp := putScrollback(m, `{"scrollback":2}`); resp.Code != 500 {
		t.Fatalf("write failure returned %d: %s", resp.Code, resp.Body)
	}
	get(0)
	if lines, err := readScrollback(m.store.path); err != nil || lines != 0 {
		t.Fatalf("failed write changed disk: %d %v", lines, err)
	}

	for _, invalid := range []string{`{}`, `{"scrollback":null}`, `{"scrollback":1.5}`, `{"scrollback":-1}`, `{"scrollback":1000001}`, `{"scrollback":0}x`} {
		dir := t.TempDir()
		path := filepath.Join(dir, "settings.json")
		writeStoreFixture(t, path, invalid)
		if _, err := readScrollback(filepath.Join(dir, dbFilename)); err == nil {
			t.Fatalf("worker accepted corrupt settings %q", invalid)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != invalid {
			t.Fatalf("worker changed corrupt file: %q, %v", data, err)
		}
		restarted := testStore(t, dir)
		if got, err := queryScrollback(t.Context(), restarted.db); err != nil || got != defaultScrollback {
			t.Fatalf("server did not recover default: %d %v", got, err)
		}
		backups, err := filepath.Glob(path + ".corrupt-*")
		if err != nil || len(backups) != 1 {
			t.Fatalf("corrupt backups = %v, %v", backups, err)
		}
		if data, err := os.ReadFile(backups[0]); err != nil || string(data) != invalid {
			t.Fatalf("corrupt backup = %q, %v", data, err)
		}
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "settings.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(filepath.Join(dir, dbFilename)); err == nil {
		t.Fatal("server ignored a settings I/O error")
	}

}

func TestSessionScrollbackGridsAndRPC(t *testing.T) {
	dir := t.TempDir()
	paths := sessionPaths{histDir: dir, dbPath: filepath.Join(dir, dbFilename)}
	config := &workerConfig{Argv: []string{"/bin/sh", "-c", "exec sleep 30"}, Cwd: dir, Dims: viewerDims{Cols: 80, Rows: 24}}
	s, err := startSession(paths, newID(), config, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.shutdown)

	rpc := func(lines *int) handshakeAck {
		t.Helper()
		host := &workerHost{id: s.id, paths: paths, session: s}
		server, client := net.Pipe()
		defer client.Close()
		go host.handleConn(newFrameConn(server))
		c := newFrameConn(client)
		if err := c.writeFrame(ftHandshake, mustJSON(handshakeReq{Op: scrollbackOp, UUID: s.id, Scrollback: lines})); err != nil {
			t.Fatal(err)
		}
		kind, body, err := readFrameDeadline(client, frameBudget)
		var ack handshakeAck
		if err != nil || kind != ftHandshakeAck || json.Unmarshal(body, &ack) != nil || ack.UUID != s.id {
			t.Fatalf("RPC ack: %v %s %v", kind, body, err)
		}
		return ack
	}
	writeLines := func(start, count int) {
		t.Helper()
		var output bytes.Buffer
		for i := start; i < start+count; i++ {
			fmt.Fprintf(&output, "history-%06d %s\r\n", i, strings.Repeat("x", 64))
		}
		s.handleOutput(output.Bytes())
	}
	check := func(lines int, minRows, maxRows uint, present, absent string) {
		t.Helper()
		s.gridMu.Lock()
		defer s.gridMu.Unlock()
		for name, term := range map[string]*libghostty.Terminal{"grid": s.grid, "shadow": s.shadow} {
			limit, err := term.ScrollbackMaxLines()
			if err != nil || (lines == 0 && limit != nil) || (lines != 0 && (limit == nil || *limit != uint(lines))) {
				t.Fatalf("%s line limit = %v err=%v want=%d", name, limit, err, lines)
			}
			byteLimit, err := term.ScrollbackMaxBytes()
			if err != nil || byteLimit != nil {
				t.Fatalf("%s byte limit = %v err=%v", name, byteLimit, err)
			}
			rows, err := term.ScrollbackRows()
			if err != nil || rows < minRows || rows > maxRows {
				t.Fatalf("%s history = %d rows, want [%d,%d], err=%v", name, rows, minRows, maxRows, err)
			}
			snapshot, err := formatVT(term)
			if err != nil || !bytes.Contains(snapshot, []byte(present)) || (absent != "" && bytes.Contains(snapshot, []byte(absent))) {
				t.Fatalf("%s snapshot expected %q and excluded %q: %v", name, present, absent, err)
			}
		}
	}
	var store *store
	apply := func(lines int) {
		t.Helper()
		if err := writeScrollback(store.db, lines); err != nil {
			t.Fatal(err)
		}
		if ack := rpc(&lines); !ack.OK {
			t.Fatalf("set %d: %+v", lines, ack)
		}
	}

	writeLines(1, 2000)
	check(10000, 1900, 2010, "history-000001", "")
	belowRange, aboveRange := -1, maxScrollback+1
	for _, lines := range []*int{nil, &belowRange, &aboveRange} {
		if ack := rpc(lines); ack.OK || ack.Reason == "" {
			t.Fatalf("invalid parameters accepted: %+v", ack)
		}
	}
	missing := 200
	if ack := rpc(&missing); ack.OK || ack.Reason != "配置已过期" {
		t.Fatalf("missing-file default did not reject stale RPC: %+v", ack)
	}
	defaultValue := defaultScrollback
	if ack := rpc(&defaultValue); !ack.OK {
		t.Fatalf("missing-file default rejected matching RPC: %+v", ack)
	}

	store = testStore(t, dir)
	apply(200)
	check(200, 1, 1000, "history-002000", "history-000001")
	writeLines(2001, 1000)
	check(200, 1, 1000, "history-003000", "history-002000")
	apply(5000)
	check(5000, 1, 1000, "history-003000", "history-000001")
	apply(0)
	if ack := rpc(&missing); ack.OK || ack.Reason != "配置已过期" {
		t.Fatalf("late RPC accepted: %+v", ack)
	}
	if _, err := store.db.Exec("UPDATE settings SET value='invalid' WHERE key='scrollback'"); err != nil {
		t.Fatal(err)
	}
	if ack := rpc(&missing); ack.OK || !strings.Contains(ack.Reason, "读取回滚设置失败") {
		t.Fatalf("corrupt settings permitted an update: %+v", ack)
	}
	paths.dbPath = dir // A directory where SQLite expects a file.
	if ack := rpc(&missing); ack.OK || !strings.Contains(ack.Reason, "读取回滚设置失败") {
		t.Fatalf("settings I/O failure permitted an update: %+v", ack)
	}
	check(0, 1, 1000, "history-003000", "history-000001")
	writeLines(3001, 12500)
	check(0, 12500, 13500, "history-015500", "history-000001")
}

func TestScrollbackBroadcastClassificationAndOrdering(t *testing.T) {
	m := testManager(t)
	for _, reason := range []string{"未知 worker 操作", "会话正在结束", "bad identity"} {
		id := newID()
		socket := filepath.Join(m.workersDir, id+".sock")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		h := &workerHandle{uuid: id, socketPath: socket}
		m.sessions[id] = h
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				fc := newFrameConn(conn)
				kind, payload, err := readFrameDeadline(conn, frameBudget)
				var req handshakeReq
				if err == nil && kind == ftHandshake && json.Unmarshal(payload, &req) == nil {
					ack := handshakeAck{Op: req.Op, UUID: id, Reason: reason}
					if reason == "bad identity" {
						ack.UUID = "other"
					}
					_ = fc.writeFrame(ftHandshakeAck, mustJSON(ack))
				}
				_ = fc.close()
			}
		}()
		t.Cleanup(func() {
			_ = listener.Close()
			<-done
			delete(m.sessions, id)
		})
	}
	h, err := createTestShell(m, "broadcast")
	if err != nil {
		t.Fatal(err)
	}
	// Both requests may win the lock first. The resulting disk value and worker
	// must agree, and both broadcasts must have observed all four handles.
	var concurrent sync.WaitGroup
	results := make(chan settingsResult, 2)
	for _, lines := range []int{200, 0} {
		concurrent.Go(func() {
			reply := putScrollback(m, fmt.Sprintf(`{"scrollback":%d}`, lines))
			var result settingsResult
			if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Errorf("concurrent PUT %d: %d %s", lines, reply.Code, reply.Body)
			}
			results <- result
		})
	}
	concurrent.Wait()
	close(results)
	for result := range results {
		if result.Applied != 1 || result.Unsupported != 1 || result.Failed != 2 {
			t.Fatalf("broadcast counts across four handles: %+v", result)
		}
	}
	if len(m.sessions) != 4 {
		t.Fatalf("rejected replies dropped handles: %d/4 left", len(m.sessions))
	}
	lines, err := readScrollback(m.store.path)
	if err != nil || lines != m.currentScrollback() {
		t.Fatalf("disk and manager differ: %d %d %v", lines, m.currentScrollback(), err)
	}
	assertWorkerHistory(t, h.socketPath, h.uuid, nil, lines == 0)
}

const testScrollbackSocketEnv = "LIMPET_TEST_SCROLLBACK_SOCKET"

// Installed only in the test worker process, before it starts serving.
func installTestWorkerScrollbackReader() {
	socket := os.Getenv(testScrollbackSocketEnv)
	if socket == "" {
		return
	}
	var calls atomic.Int32
	syncPoint := func(stage string, value int) error {
		c, err := net.DialTimeout("unix", socket, 2*time.Second)
		if err != nil {
			return err
		}
		defer c.Close()
		if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(c, "%s %d\n", stage, value); err != nil {
			return err
		}
		_, err = c.Read(make([]byte, 1))
		return err
	}
	workerScrollbackReader = func(path string) (int, error) {
		call := calls.Add(1)
		if call == 1 {
			if err := syncPoint("before-first", 0); err != nil {
				return 0, err
			}
		}
		lines, err := readScrollback(path)
		if err != nil || call > 2 {
			return lines, err
		}
		return lines, syncPoint(fmt.Sprintf("read-%d", call), lines)
	}
}

func listenTestScrollback(t *testing.T, dir string) *net.UnixListener {
	t.Helper()
	socket := filepath.Join(dir, "scrollback-test.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	t.Setenv(testScrollbackSocketEnv, socket)
	return l
}

func waitTestScrollback(t *testing.T, l *net.UnixListener, wantStage string, wantValue int) func() {
	t.Helper()
	_ = l.SetDeadline(time.Now().Add(3 * time.Second))
	c, err := l.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	want := fmt.Sprintf("%s %d\n", wantStage, wantValue)
	if err != nil || line != want {
		t.Fatalf("worker read sync point = %q, want %q: %v", line, want, err)
	}
	return func() {
		t.Helper()
		if _, err := c.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
	}
}

const historyCommand = "i=1; while [ \"$i\" -le 2500 ]; do printf 'SCROLL-LINE-%06d\\n' \"$i\"; i=$((i+1)); done; printf 'SCROLL-FINISHED\\n'"

func assertWorkerHistory(t *testing.T, socket, id string, first *frameConn, keepOldest bool) {
	t.Helper()
	if first == nil {
		c, ack, err := attachWorker(socket, id)
		if err != nil || !ack.OK {
			t.Fatalf("attach for history output: %+v %v", ack, err)
		}
		defer c.close()
		first = c
	}
	if err := first.writeFrame(ftInput, []byte(historyCommand+"\r")); err != nil {
		t.Fatal(err)
	}
	readOutput := func(c *frameConn) string {
		t.Helper()
		_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
		var all bytes.Buffer
		for !(bytes.Contains(all.Bytes(), []byte("SCROLL-LINE-002500")) && bytes.Contains(all.Bytes(), []byte("SCROLL-FINISHED"))) {
			kind, body, err := c.readFrame()
			if err != nil {
				t.Fatalf("waiting for numbered history after %d bytes: %v", all.Len(), err)
			}
			if kind == ftOutput {
				all.Write(body)
			}
		}
		return all.String()
	}
	readOutput(first)
	replay, ack, err := attachWorker(socket, id)
	if err != nil || !ack.OK {
		t.Fatalf("attach for replay: %+v %v", ack, err)
	}
	defer replay.close()
	output := readOutput(replay)
	if strings.Contains(output, "SCROLL-LINE-000001") != keepOldest {
		t.Fatalf("oldest line retention: got %t want %t, %d replay bytes",
			!keepOldest, keepOldest, len(output))
	}
}

func TestWebCreateScrollbackABA(t *testing.T) {
	m := testManager(t)
	requireScrollbackPut(t, m, 200)
	l := listenTestScrollback(t, filepath.Dir(m.store.path))
	type created struct {
		handle *workerHandle
		err    error
	}
	createdWorker := make(chan created, 1)
	go func() {
		h, err := createTestShell(m, "aba")
		createdWorker <- created{h, err}
	}()
	assertPendingPut := func(lines int) {
		t.Helper()
		result := requireScrollbackPut(t, m, lines)
		if result.Applied+result.Unsupported+result.Failed != 0 {
			t.Fatalf("pending worker was in broadcast: %+v", result)
		}
	}
	first := waitTestScrollback(t, l, "before-first", 0)
	assertPendingPut(0)
	first()
	readMiddle := waitTestScrollback(t, l, "read-1", 0)
	assertPendingPut(200)
	readMiddle()
	waitTestScrollback(t, l, "read-2", 200)()
	select {
	case result := <-createdWorker:
		if result.err != nil {
			t.Fatal(result.err)
		}
		assertWorkerHistory(t, result.handle.socketPath, result.handle.uuid, nil, false)
	case <-time.After(6 * time.Second):
		t.Fatal("Web create did not complete")
	}
}

func TestCLIStartRechecksScrollbackUnderGridLock(t *testing.T) {
	m := testManager(t)
	dir := filepath.Dir(m.store.path)
	l := listenTestScrollback(t, dir)
	requireScrollbackPut(t, m, 200)
	paths, id, socket := startTestCLIWorker(t, dir, dir, "/bin/sh", "-i")
	lines := defaultScrollback
	if ack, err := workerOp(socket, handshakeReq{Op: scrollbackOp, UUID: id, Scrollback: &lines}, frameBudget); err != nil || ack.OK || ack.Reason != "会话尚未就绪" {
		t.Fatalf("pre-start ack: %+v %v", ack, err)
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	first := newFrameConn(conn)
	defer first.close()
	if err := first.writeFrame(ftHandshake, mustJSON(handshakeReq{Op: "start", UUID: id})); err != nil {
		t.Fatal(err)
	}

	waitTestScrollback(t, l, "before-first", 0)()
	initial := waitTestScrollback(t, l, "read-1", 200)
	if err := writeScrollback(m.store.db, 0); err != nil {
		t.Fatal(err)
	}
	initial()
	recheck := waitTestScrollback(t, l, "read-2", 0)
	if ack, err := probeWorker(socket, id); err != nil || !ack.readyFor(id) {
		t.Fatalf("CLI recheck happened before publication: %+v %v", ack, err)
	}
	saved := make(chan *httptest.ResponseRecorder, 1)
	go func() { saved <- putScrollback(m, `{"scrollback":200}`) }()
	deadline := time.Now().Add(frameBudget)
	for {
		got, err := readScrollback(paths.dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if got == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("PUT did not commit while CLI recheck held gridMu")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case reply := <-saved:
		t.Fatalf("PUT broadcast bypassed the recheck lock: %s", reply.Body)
	case <-time.After(100 * time.Millisecond):
	}
	recheck()
	select {
	case reply := <-saved:
		var result settingsResult
		if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &result) != nil || result.Applied != 1 {
			t.Fatalf("PUT after recheck: %d %s", reply.Code, reply.Body)
		}
	case <-time.After(frameBudget):
		t.Fatal("PUT did not finish after recheck")
	}
	for _, want := range []frameType{ftHandshakeAck, ftReady} {
		if kind, body, err := readFrameDeadline(conn, frameBudget); kind != want || err != nil {
			t.Fatalf("CLI preamble after recheck: %v %s %v", kind, body, err)
		}
	}
	assertWorkerHistory(t, socket, id, first, false)
}

func TestLegacySettingsBackupFailure(t *testing.T) {
	store := testStore(t, t.TempDir())
	if _, err := store.db.Exec("DELETE FROM store_meta"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for len(dir) < 4074 {
		componentLen := min(200, 4075-len(dir)-1)
		dir = filepath.Join(dir, strings.Repeat("x", componentLen))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "settings.json")
	writeStoreFixture(t, path, "{}")
	conn, err := store.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := migrateLegacy(t.Context(), conn, dir); err == nil || !strings.Contains(err.Error(), "备份损坏文件") {
		t.Fatalf("expected backup error after importing, got %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "{}" {
		t.Fatalf("backup failure lost the original file: %q %v", got, err)
	}
}
