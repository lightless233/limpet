package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"go.mitchellh.com/libghostty"
)

func waitStatus(t *testing.T, status *workerStatus, matches func(statusSnapshot) bool) statusSnapshot {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		current := status.snapshot()
		if matches(current) {
			return current
		}
		if time.Now().After(deadline) {
			t.Fatalf("状态未收敛: %+v, status=%+v", current, current.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func statusReport(state libghostty.ProgramStatusState, id string) libghostty.ProgramStatus {
	return libghostty.ProgramStatus{State: state, ID: id, Progress: -1}
}

func TestStatusRecords(t *testing.T) {
	const (
		idle    = libghostty.ProgramStatusStateIdle
		work    = libghostty.ProgramStatusStateWorking
		done    = libghostty.ProgramStatusStateDone
		blocked = libghostty.ProgramStatusStateBlocked
		failed  = libghostty.ProgramStatusStateError
		reset   = libghostty.ProgramStatusStateClear
	)
	records := statusRecords{items: make(map[string]statusRecord)}
	root := statusReport(done, "")
	root.App, root.Message, root.Title = "codex", " work\u202e\u061c\u200d\t \n done\x00 ", "private title"
	records.apply(root)
	a := records.snapshot("")
	if a.Harness != "" || a.Status.Message != "work done" || a.Status.Progress != nil || a.AttentionSeq == 0 {
		t.Fatalf("根状态错误: %+v, %+v", a, a.Status)
	}
	b, child := statusReport(blocked, "test/run"), statusReport(work, "test")
	child.App = "agy"
	b.Kind, b.Progress = libghostty.ProgramStatusKindPermission, 0
	records.apply(child)
	records.apply(b)
	block := records.snapshot("")
	if block.AttentionSeq <= a.AttentionSeq || block.Status.Kind != "permission" ||
		block.Status.Progress == nil || *block.Status.Progress != 0 || records.representative().report.App != "agy" {
		t.Fatalf("blocked 应覆盖 working，保留 0%% 与最近父 App: %+v, %+v", block, block.Status)
	}
	records.apply(statusReport(work, "test")) // replace; inherit from root now
	b.Progress, b.Title = 9, "ignored"
	records.apply(b)
	if next := records.snapshot(""); next.AttentionSeq != block.AttentionSeq ||
		*next.Status.Progress != 9 || records.representative().report.App != "codex" {
		t.Fatalf("progress 或动态继承错误: %+v, %+v", next, next.Status)
	}
	b.Kind, b.Progress, b.Message = libghostty.ProgramStatusKindQuestion, -1, "reply"
	records.apply(b)
	next := records.snapshot("")
	if next.AttentionSeq <= block.AttentionSeq || next.Status.Progress != nil || next.Status.Kind != "question" {
		t.Fatalf("更换 blocked 请求未提醒或未整条替换: %+v, %+v", next, next.Status)
	}
	wire, err := json.Marshal(next)
	if err != nil || strings.Contains(string(wire), "ignored") || strings.Contains(string(wire), "title") {
		t.Fatalf("title 泄漏: %s, %v", wire, err)
	}
	records.apply(statusReport(reset, "test"))
	if exposed := records.snapshot(""); exposed.AttentionSeq != a.AttentionSeq || len(records.items) != 1 {
		t.Fatalf("清子树后旧根记录重新亮起: %+v", exposed)
	}
	records.apply(statusReport(work, ""))
	records.apply(root)
	newDone := records.snapshot("")
	if newDone.AttentionSeq <= next.AttentionSeq {
		t.Fatalf("快轮次没有新的完成提醒: %+v", newDone)
	}
	records.apply(root)
	if records.snapshot("").AttentionSeq != newDone.AttentionSeq {
		t.Fatal("连续完成重复提醒")
	}
	for _, state := range []libghostty.ProgramStatusState{idle, failed, work, blocked} {
		records.apply(statusReport(state, strconv.Itoa(int(state))))
		want := map[libghostty.ProgramStatusState]string{idle: "done", failed: "error", work: "working", blocked: "blocked"}[state]
		if got := records.snapshot("").Status.State; got != want {
			t.Fatalf("代表状态 = %s，预期 %s", got, want)
		}
	}
	records.apply(statusReport(reset, ""))
	for i := range statusCapacity {
		records.apply(statusReport(idle, strconv.Itoa(i)))
	}
	records.apply(statusReport(idle, "0"))
	records.apply(statusReport(idle, "latest"))
	if _, exists := records.items["1"]; exists || len(records.items) != statusCapacity ||
		records.items["0"].rev == 0 || records.representative().report.ID != "latest" {
		t.Fatal("记录上限、LRU 或同优先级顺序错误")
	}
	if got := cleanStatusMessage(strings.Repeat("字", 121)); got != strings.Repeat("字", 119)+"…" {
		t.Fatalf("rune 截断错误: %q", got)
	}
	if !statusEqual(&harnessStatus{State: "done", UpdatedAt: 1}, &harnessStatus{State: "done", UpdatedAt: 2}) {
		t.Fatal("updatedAt 影响快照等值判断")
	}
}

func TestStatusQueue(t *testing.T) {
	const (
		working = libghostty.ProgramStatusStateWorking
		done    = libghostty.ProgramStatusStateDone
		idle    = libghostty.ProgramStatusStateIdle
		reset   = libghostty.ProgramStatusStateClear
	)
	t.Run("ordered", func(t *testing.T) {
		s := newWorkerStatus()
		reports := []libghostty.ProgramStatus{
			statusReport(working, "job"), statusReport(done, "job"), statusReport(idle, "job"),
			statusReport(reset, "job"), statusReport(done, "job/child"),
		}
		for _, report := range reports {
			s.enqueue(statusEvent{report: report})
		}
		for i, report := range reports {
			if s.queue[i].report != report {
				t.Fatalf("队列乱序 %d: %+v", i, s.queue[i])
			}
		}
	})
	t.Run("coalesced", func(t *testing.T) {
		s := newWorkerStatus()
		s.enqueue(statusEvent{report: statusReport(done, "job")})
		s.enqueue(statusEvent{report: statusReport(working, "job")})
		for i := range statusCapacity - 3 {
			s.enqueue(statusEvent{report: statusReport(idle, strconv.Itoa(i))})
		}
		s.enqueue(statusEvent{report: statusReport(working, "job")})
		s.enqueue(statusEvent{report: statusReport(done, "job")})
		if s.count != statusCapacity || s.epoch != 0 {
			t.Fatal("可覆盖的 working 占满队列后触发了降级")
		}
		records := statusRecords{items: make(map[string]statusRecord)}
		for _, event := range s.queue[:s.count] {
			records.apply(event.report)
		}
		if records.items["job"].alertSeq != 2 {
			t.Fatalf("合并后没有保留 working 履历: %+v", records.items["job"])
		}
	})
	t.Run("overflow", func(t *testing.T) {
		s := newWorkerStatus()
		s.publish(statusSnapshot{Status: &harnessStatus{State: "done"}, AttentionSeq: 1}, statusSnapshot{}, time.Now(), 0)
		fill := func() {
			s.enqueue(statusEvent{report: statusReport(working, "job")})
			s.enqueue(statusEvent{report: statusReport(reset, "")})
			s.enqueue(statusEvent{report: statusReport(working, "job")})
			for i := range statusCapacity - 2 {
				s.enqueue(statusEvent{report: statusReport(done, strconv.Itoa(i))})
			}
		}
		filled := make(chan struct{})
		go func() {
			fill()
			close(filled)
		}()
		select {
		case <-filled:
		case <-time.After(time.Second):
			t.Fatal("生产者在超载时阻塞")
		}
		if s.count != 1 || s.epoch != 1 || !s.queue[0].reset || !s.queue[0].rootClear {
			t.Fatalf("不可合并满队列没有降级: count=%d, epoch=%d, first=%+v", s.count, s.epoch, s.queue[0])
		}
		ptyFile, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		defer ptyFile.Close()
		s.start(ptyFile, 0, "", "", "", new(atomic.Int64))
		defer s.finish()
		waitStatus(t, s, func(snapshot statusSnapshot) bool { return snapshot.StatusSeq == 2 && snapshot.Status == nil })
		s.enqueue(statusEvent{report: statusReport(done, "recover")})
		waitStatus(t, s, func(snapshot statusSnapshot) bool {
			return snapshot.StatusSeq == 3 && snapshot.Status != nil && snapshot.Status.State == "done"
		})
	})
}

func startStatusSession(t *testing.T, dir string, argv ...string) *session {
	t.Helper()
	s, err := startSession(sessionPaths{histDir: dir, dbPath: filepath.Join(dir, dbFilename)},
		newID(), &workerConfig{Argv: argv, Cwd: dir, Dims: viewerDims{Cols: 80, Rows: 24}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.shutdown)
	return s
}

func TestStatusOSC(t *testing.T) {
	s := startStatusSession(t, t.TempDir(), "/bin/sleep", "30")
	write := func(osc string) { s.handleOutput([]byte(osc)) }
	write("\x1b]7501;state=done:app=codex\a")
	a := waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Status != nil && p.Status.State == "done" })
	if a.Harness != "" {
		t.Fatal("未经 PTY 实证的 app 启用了 harness")
	}
	write("\x1b]7501;state=working\x1b\\\x1b]7501;state=done\a")
	b := waitStatus(t, s.status, func(p statusSnapshot) bool { return p.AttentionSeq > a.AttentionSeq })
	if b.Status.State != "done" || b.StatusSeq != a.StatusSeq+1 {
		t.Fatalf("快轮次应跳过 working 防抖直接发布完成: %+v, %+v", b, b.Status)
	}
	write("\x1b]7501;state=working\a\x1b]7501;state=idle\a")
	c := waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Status != nil && p.Status.State == "idle" })
	if c.StatusSeq != b.StatusSeq+1 {
		t.Fatal("短 working 发布了中间状态")
	}
	write("\x1b]7501;state=working:progress=0\a")
	d := waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Status != nil && p.Status.State == "working" })
	write("\x1b]7501;state=working:progress=1\a\x1b]7501;state=working:progress=5\a")
	e := waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Status.Progress != nil && *p.Status.Progress == 5 })
	if e.StatusSeq != d.StatusSeq+1 || e.AttentionSeq != 0 {
		t.Fatal("working 进度节流错误")
	}
	for _, progress := range []int{98, 100, 3, 0} {
		write("\x1b]7501;state=working:progress=" + strconv.Itoa(progress) + "\a")
		next := waitStatus(t, s.status, func(p statusSnapshot) bool { return p.StatusSeq > e.StatusSeq })
		if next.Status.Progress == nil || *next.Status.Progress != progress ||
			next.Status.UpdatedAt-e.Status.UpdatedAt >= 500 {
			t.Fatalf("进度 %d 没有在节流窗口内发布: %+v", progress, next.Status)
		}
		e = next
	}
	write("\x1bc")
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.StatusSeq > e.StatusSeq && p.Status == nil })
}

func TestHarnessFirstReport(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '\\033]7501;state=done:app=codex\\007'\nsleep 15\n"
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PS1", "test> ")
	s := startStatusSession(t, dir, "/bin/bash", "--noprofile", "--norc", "-i")
	if _, err := s.ptmx.WriteString("./codex\n"); err != nil {
		t.Fatal(err)
	}
	first := waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Status != nil && p.Status.State == "done" })
	if first.StatusSeq != 1 || first.Harness != "codex" {
		t.Fatalf("首条 OSC 快照未同时确认 Harness: %+v", first)
	}
}

func TestHarnessSlowWrapper(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("/bin/sleep", filepath.Join(dir, "codex")); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n: > wrapper-ready\nread -r line\nexec ./codex 15\n"
	if err := os.WriteFile(filepath.Join(dir, "custom-launcher"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PS1", "test> ")
	s := startStatusSession(t, dir, "/bin/bash", "--noprofile", "--norc", "-i")
	if _, err := s.ptmx.WriteString("./custom-launcher\n"); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(dir, "wrapper-ready")
	if !waitFile(ready, time.Second) {
		t.Fatal("包装脚本未就绪")
	}
	// Let the worker cache the external group while its leader is still the script.
	time.Sleep(foregroundInterval + 50*time.Millisecond)
	fg := foregroundProcess{ptmx: s.ptmx, base: s.cmd.Process.Pid, shell: true}
	wrapped := fg.inspect()
	if wrapped.group == 0 || wrapped.group == fg.base || wrapped.name != "" {
		t.Fatalf("包装脚本未持有独立前台进程组: %+v", wrapped)
	}
	if _, err := s.ptmx.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Harness == "codex" })
	if current := fg.inspect(); current.group != wrapped.group || current.name != "codex" {
		t.Fatalf("预期在同 PGID 切入 Codex: before=%+v after=%+v", wrapped, current)
	}
}

func TestHarnessForeground(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"agy", "codex"} {
		if err := os.Symlink("/bin/sleep", filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// Linux sets comm to the script name. A noninteractive script keeps
	// its children in the same process group, like a node launcher.
	wrapper := filepath.Join(dir, "node")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nsleep 1.4\n./codex 1.8 &\nwait\nsleep 6\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PS1", "test> ")
	s := startStatusSession(t, dir, "/bin/bash", "--noprofile", "--norc", "-i")
	input := func(command string) {
		t.Helper()
		if _, err := s.ptmx.WriteString(command + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	output := func(state string) { s.handleOutput([]byte("\x1b]7501;state=" + state + ":app=antigravity\a")) }
	shell := func(p statusSnapshot) bool { return p.Harness == "" && p.Status == nil && p.StatusSeq != 0 }
	output("done")
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Status != nil && p.Status.State == "done" })
	s.handleOutput([]byte("\x1b]133;A\a"))
	waitStatus(t, s.status, shell)
	input("./agy 30")
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Harness == "agy" })
	output("done")
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Status != nil && p.Status.State == "done" })
	output("idle")
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Status != nil && p.Status.State == "idle" })
	if _, err := s.ptmx.WriteString("\x03"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s.status, shell)
	input("./agy 30")
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Harness == "agy" })
	output("error")
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Status != nil && p.Status.State == "error" })
	fg := foregroundProcess{ptmx: s.ptmx, base: s.cmd.Process.Pid, shell: true}
	if pid := fg.inspect().pid; pid == 0 {
		t.Fatal("找不到前台 agy")
	} else if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s.status, shell)
	input("./node")
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Harness == "codex" })
	waitStatus(t, s.status, shell)
}

func TestHarnessClear(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "codex")
	if err := os.Symlink("/bin/bash", prog); err != nil {
		t.Fatal(err)
	}
	s := startStatusSession(t, dir, prog, "--noprofile", "--norc", "-i")
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Harness == "codex" && p.Status.State == "idle" })
	s.handleOutput([]byte("\x1b]7501;state=clear\a"))
	cleared := waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Harness == "" && p.Status == nil })
	time.Sleep(foregroundInterval + 50*time.Millisecond)
	if got := s.status.snapshot(); got.StatusSeq != cleared.StatusSeq {
		t.Fatal("同 PGID 巡检错误重启改写")
	}
	s.handleOutput([]byte("\x1b]7501;state=idle:app=codex\a"))
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Harness == "codex" })
	s.handleOutput([]byte("\x1b]7501;state=clear\a"))
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Harness == "" && p.Status == nil })
	if _, err := s.ptmx.WriteString("sleep 3\n"); err != nil {
		t.Fatal(err)
	}
	foreground := foregroundProcess{ptmx: s.ptmx, base: s.cmd.Process.Pid, direct: true}
	deadline := time.Now().Add(foregroundInterval)
	for foreground.inspect().group == foreground.base && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(foregroundInterval + 50*time.Millisecond)
	if got := s.status.snapshot(); got.Harness != "" {
		t.Fatal("外部进程组接管时恢复了 harness")
	}
	if _, err := s.ptmx.WriteString("\x03"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.Harness == "codex" })
}

func TestStatusSingleFlight(t *testing.T) {
	base := t.TempDir()
	listener, err := listenControl(base)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	unix := listener.(*net.UnixListener)
	if err := unix.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	id := newID()
	s, err := startSession(sessionPaths{histDir: base, socketDir: filepath.Join(base, "workers"),
		dbPath: filepath.Join(base, dbFilename)}, id,
		&workerConfig{Argv: []string{"/bin/sleep", "30"}, Cwd: base, Dims: viewerDims{Cols: 80, Rows: 24}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.shutdown)
	receive := func() (net.Conn, controlRequest) {
		t.Helper()
		conn, err := unix.Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		var req controlRequest
		if err := json.NewDecoder(conn).Decode(&req); err != nil {
			t.Fatal(err)
		}
		return conn, req
	}
	respond := func(conn net.Conn) {
		t.Helper()
		if err := json.NewEncoder(conn).Encode(controlReply{}); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
	}
	s.handleOutput([]byte("\x1b]7501;state=done\a"))
	first, req := receive()
	if req.Op != "status" || req.UUID != id || req.Status.State != "done" || req.AttentionSeq == 0 {
		t.Fatalf("首条状态错误: %+v", req)
	}
	s.handleOutput([]byte("\x1b]7501;state=idle\a\x1b]7501;state=error\a"))
	waitStatus(t, s.status, func(p statusSnapshot) bool { return p.StatusSeq == req.StatusSeq+2 })
	host := workerHost{id: id, session: s}
	server, client := net.Pipe()
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(statusSendBudget / 2)); err != nil {
		t.Fatal(err)
	}
	go host.handleConn(newFrameConn(server))
	if err := writeJSONFrame(client, ftHandshake, handshakeReq{Op: "probe", UUID: id}); err != nil {
		t.Fatal(err)
	}
	kind, data, err := readFrame(client)
	var ack handshakeAck
	if err != nil || kind != ftHandshakeAck || json.Unmarshal(data, &ack) != nil ||
		ack.StatusSeq != req.StatusSeq+2 || ack.Status == nil || ack.Status.State != "error" {
		t.Fatalf("发送挂起时 probe 未直接读取最新快照: %+v, %v", ack, err)
	}
	respond(first)
	second, req := receive()
	if req.Op != "status" || req.StatusSeq != ack.StatusSeq || req.Status.State != "error" {
		t.Fatalf("发送未合并至最新快照: %+v", req)
	}
	respond(second)
	go s.shutdown()
	last, req := receive()
	if req.Op != "ended" || req.UUID != id {
		t.Fatalf("结束通知错误: %+v", req)
	}
	respond(last)
}
