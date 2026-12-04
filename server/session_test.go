package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"go.mitchellh.com/libghostty"
)

// In-process tests must leave child waiting isolated from other tests.
func startSession(paths sessionPaths, id string, config *workerConfig, first *viewer,
	reportStartFailure func(error)) (*session, error) {
	return startWorkerSession(paths, id, config, first, false, reportStartFailure)
}

func TestSessionConcurrentOutputResizeAndFinish(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()

	newGrid := func() *libghostty.Terminal {
		grid, err := libghostty.NewTerminal(libghostty.WithSize(gridCols, gridRows))
		if err != nil {
			t.Fatal(err)
		}
		return grid
	}
	dir := t.TempDir()
	s := &session{
		id:   newID(),
		ptmx: master, grid: newGrid(), shadow: newGrid(),
		curCols: gridCols, curRows: gridRows,
		queryQueue: make(chan []byte, queryQueueSize),
		viewers:    make(map[*viewer]struct{}),
		done:       make(chan struct{}),
	}
	s.rec = newRecording(s.id, dir, defaultSnapshotSchedule, s.captureSnapshot)
	defer s.grid.Close()
	defer s.shadow.Close()
	s.resize(91, 31)
	size, err := pty.GetsizeFull(master)
	if err != nil || size.Cols != 91 || size.Rows != 31 {
		t.Errorf("PTY 初始 resize = %v, err=%v", size, err)
	}

	// finish 前同步写入唯一标记：无论并发窗口如何交错，退出必落盘必须保住它。
	beforeFinish := []byte("beforeFinish-mark-7q3z")
	s.handleOutput(beforeFinish)

	var routines sync.WaitGroup
	ready := make(chan struct{}, 4)
	stop := make(chan struct{})
	run := func(op func()) {
		routines.Go(func() {
			op()
			ready <- struct{}{}
			for {
				select {
				case <-stop:
					return
				default:
					op()
				}
			}
		})
	}
	batch := []byte("concurrent output\r\n")
	run(func() { s.handleOutput(batch) })
	run(func() { s.resize(92, 25) })
	run(func() { s.resize(70, 27) })
	run(func() {
		_, _, _, _, _ = s.rebuildFor(new(viewer))
		_, _ = s.currentDims()
	})
	for range cap(ready) {
		<-ready
	}
	s.finish(exitMsg{Reason: "test"})
	close(stop)
	routines.Wait()

	if _, _, _, _, err := s.rebuildFor(new(viewer)); err == nil {
		t.Error("已关闭的网格仍允许重建")
	}
	if cols, rows := s.currentDims(); cols != 0 || rows != 0 {
		t.Errorf("关闭后仍返回网格尺寸 %dx%d", cols, rows)
	}
	// finish 返回后写入可区分的 afterFinish 标记：冻结切点（及销毁后的 nil 网格）
	// 必须拒收，归档不得包含它。
	afterFinish := []byte("afterFinish-mark-9k4w")
	s.resize(80, 24)
	activity := s.lastActive.Load()
	s.handleOutput(afterFinish)
	if s.lastActive.Load() != activity {
		t.Error("关闭后的输出推进了活动时间")
	}

	vt := readArchive(t, dir, s.id, ".vt.gz")
	txt := readArchive(t, dir, s.id, ".txt.gz")
	if !bytes.Contains(vt, beforeFinish) || !bytes.Contains(txt, beforeFinish) {
		t.Error("两份归档均未包含 finish 前的唯一标记")
	}
	if bytes.Contains(vt, afterFinish) || bytes.Contains(txt, afterFinish) {
		t.Error("归档包含了 finish 之后的写入")
	}
}

func TestSessionLastActivityFromPTYThroughEnded(t *testing.T) {
	m := testManager(t)
	base := filepath.Dir(m.workersDir)
	t.Setenv("HOME", base)
	listener, err := listenControl(base)
	if err != nil {
		t.Fatal(err)
	}
	controlDone := make(chan struct{})
	go func() {
		defer close(controlDone)
		m.serveControl(listener)
	}()
	defer func() {
		_ = listener.Close()
		<-controlDone
	}()

	id := newID()
	ready := filepath.Join(base, "ready")
	release := filepath.Join(base, "release")
	s, err := startSession(sessionPaths{histDir: filepath.Join(base, "history"), socketDir: m.workersDir, dbPath: m.store.path},
		id, &workerConfig{Cwd: base, Dims: viewerDims{Cols: 80, Rows: 24}, Argv: []string{
			"/bin/sh", "-c", `stty -echo && : > "$1" || exit 1; while [ ! -e "$2" ]; do sleep 0.01; done; printf 'tail\n'`, "sh", ready, release,
		}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.shutdown()
	m.mu.Lock()
	err = m.registerSessionLocked(id, regEntry{Name: "quiet", CreatedAt: s.createdAt, Cwd: base})
	if err == nil {
		m.sessions[id] = &workerHandle{uuid: id, socketPath: filepath.Join(m.workersDir, id+".sock")}
	}
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
			t.Fatalf("静默子进程未就绪: %v", err)
		}
	}
	initial := s.createdAt.UnixMilli()
	if got := s.lastActive.Load(); got != initial {
		t.Fatalf("静默启动活动时间 = %d, want %d", got, initial)
	}
	v := newViewer(nil, 0)
	s.resize(92, 25)
	if !s.writeViewerInput(v, nil) || !s.writeViewerInput(v, []byte("\x1b[?1;2c")) || s.lastActive.Load() != initial {
		t.Fatal("resize、空输入或终端查询应答推进了活动时间")
	}
	s.handleOutput(nil)
	if s.lastActive.Load() != initial {
		t.Fatal("空输出推进了活动时间")
	}
	time.Sleep(2 * time.Millisecond)
	if !s.writeViewerInput(v, []byte("user")) || s.lastActive.Load() <= initial {
		t.Fatal("真实用户输入未推进活动时间")
	}
	inputActivity := s.lastActive.Load()
	time.Sleep(2 * time.Millisecond)
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		t.Fatal("子进程输出尾帧后未退出")
	}
	final := s.lastActive.Load()
	if final <= inputActivity || m.get(id) != nil {
		t.Fatalf("尾输出未推进或 ended 未移除会话: input=%d final=%d", inputActivity, final)
	}
	var nanos int64
	if err := m.store.db.QueryRow("SELECT updated_at FROM open_workspaces WHERE workspace_key=''").Scan(&nanos); err != nil || nanos != time.UnixMilli(final).UnixNano() {
		t.Fatalf("未再次 probe 时 SQLite 活动时间 = %d, %v; worker final=%dms", nanos, err, final)
	}
}

func TestViewerReplayAndResizeOrder(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	newGrid := func() *libghostty.Terminal {
		t.Helper()
		grid, err := libghostty.NewTerminal(libghostty.WithSize(gridCols, gridRows))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(grid.Close)
		return grid
	}
	s := &session{
		ptmx: master, grid: newGrid(), shadow: newGrid(), curCols: gridCols, curRows: gridRows,
		viewers: make(map[*viewer]struct{}),
	}
	worker, client := net.Pipe()
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	v := newViewer(newFrameConn(worker), 1<<62)
	if !s.addViewer(v) {
		t.Fatal("接入失败")
	}
	s.handleOutput([]byte("\x1b[2;3Hsnapshot"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.serveViewer(v, handshakeAck{OK: true}, true)
	}()
	defer func() {
		_ = client.Close()
		<-done
	}()
	if kind, _, err := readFrame(client); err != nil || kind != ftHandshakeAck {
		t.Fatalf("握手 = %v, %v", kind, err)
	}
	var header [5]byte
	if _, err := io.ReadFull(client, header[:]); err != nil || frameType(header[0]) != ftReady {
		t.Fatalf("ready 帧头 = %v, %v", header, err)
	}
	// Keep the viewer writer blocked in ready while publishing output on both sides of a resize.
	before := "\x1b[4;7Hbefore"
	after := "\x1b[5;111Hafter"
	s.handleOutput([]byte(before))
	s.resize(120, 34)
	s.handleOutput([]byte(after))
	s.ending.Store(true)
	s.viewersMu.Lock()
	s.end = exitMsg{Reason: "test"}
	close(v.queue)
	s.viewersMu.Unlock()
	ready := make([]byte, binary.BigEndian.Uint32(header[1:]))
	if _, err := io.ReadFull(client, ready); err != nil {
		t.Fatalf("读取 ready: %v", err)
	}
	if size, ok := decodeSize(ready); !ok || size != (sizeMsg{Cols: 80, Rows: 24, FullWidth: true}) {
		t.Fatalf("快照尺寸与能力 = %q", ready)
	}
	read := func(want frameType) []byte {
		t.Helper()
		kind, body, err := readFrame(client)
		if err != nil || kind != want {
			t.Fatalf("帧 = %v %q (%v)，期望 %v", kind, body, err, want)
		}
		return body
	}
	renderer := newGrid()
	feedGround(renderer, read(ftOutput))
	if body := read(ftLive); len(body) != 0 {
		t.Fatalf("live 帧载荷 = %q", body)
	}
	if body := read(ftOutput); string(body) != before {
		t.Fatalf("resize 前的 VT = %q", body)
	} else {
		feedGround(renderer, body)
	}
	dims, ok := decodeSize(read(ftSize))
	if !ok || dims != (sizeMsg{Cols: 120, Rows: 34}) {
		t.Fatalf("实时尺寸 = %+v", dims)
	}
	if err := renderer.Resize(dims.Cols, dims.Rows, 0, 0); err != nil {
		t.Fatal(err)
	}
	if body := read(ftOutput); string(body) != after {
		t.Fatalf("resize 后的 VT = %q", body)
	} else {
		feedGround(renderer, body)
	}
	read(ftExit)
	want, err := formatVT(s.grid)
	got, renderErr := formatVT(renderer)
	if err != nil || renderErr != nil || !bytes.Equal(got, want) {
		t.Fatalf("重放网格与 worker 不一致\n渲染: %q\nworker: %q\n错误: %v / %v", got, want, renderErr, err)
	}
}

func TestReapTreeReclaimsAdoptedOrphan(t *testing.T) {
	if os.Getenv("LIMPET_TEST_REAPER") == "1" {
		checkReaperInChild(t)
		return
	}
	// reapTree 所在的 worker 独占它的子进程。用单独进程复现这个边界。
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReapTreeReclaimsAdoptedOrphan$")
	cmd.Env = append(os.Environ(), "LIMPET_TEST_REAPER=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("worker 回收测试失败: %v\n%s", err, output)
	}
}

func checkReaperInChild(t *testing.T) {
	if err := setSubreaper(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pidFile, readyFile := filepath.Join(dir, "pid"), filepath.Join(dir, "ready")
	cmd := exec.Command("/bin/sh", "-c", `
		setsid /bin/sh -c 'trap "" HUP TERM; printf ready > "$1"; exec sleep 12' orphan "$1" &
		printf '%s\n' "$!" > "$2"
	`, "shell", readyFile, pidFile)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	defer func() {
		if !reaped {
			reapTree(cmd.Process.Pid)
		}
		_ = cmd.Process.Release()
	}()

	deadline := time.Now().Add(3 * time.Second)
	var orphanPID int
	var adopted bool
	for time.Now().Before(deadline) {
		pid, err := os.ReadFile(pidFile)
		if err == nil {
			orphanPID, _ = strconv.Atoi(strings.TrimSpace(string(pid)))
		}
		if orphanPID > 0 {
			status, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", orphanPID))
			_, readyErr := os.Stat(readyFile)
			group, groupErr := syscall.Getpgid(orphanPID)
			adopted = readyErr == nil && groupErr == nil && group != cmd.Process.Pid &&
				strings.Contains(string(status), fmt.Sprintf("\nPPid:\t%d\n", os.Getpid()))
			if adopted {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !adopted {
		t.Fatal("未建立忽略 HUP/TERM 且已过继到 worker 的独立作业")
	}
	reapTree(cmd.Process.Pid)
	reaped = true
	if err := syscall.Kill(orphanPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("回收后孤儿进程 %d 仍存在，signal(0) = %v", orphanPID, err)
	}
	if _, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); !errors.Is(err, syscall.ECHILD) {
		t.Errorf("仍有未收割的子进程，Wait4 = %v", err)
	}
}

func TestSubreaperReapsOrphansWhileRunning(t *testing.T) {
	for _, tc := range []struct {
		name, afterRelease, reason string
		code                       int
	}{
		{"exit", "exit 7", "command-exit", 7},
		{"signal", "kill -TERM $$", "command-exit", 128 + int(syscall.SIGTERM)},
		{"stop", "", "killed", 128 + int(syscall.SIGKILL)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := `
				/bin/sh -c 'sleep 20 & echo "$!" > orphan-1; sleep 20 & echo "$!" > orphan-2'
			`
			if tc.name == "stop" {
				script += "trap '' HUP TERM\n"
			}
			script += `
				: > main-ready
				while [ ! -f release-main ]; do sleep .02; done
			` + tc.afterRelease
			paths, id, socket := cliTestWorker(t, "/bin/sh", "-c", script)
			fc, ack, err := openWorker(socket, handshakeReq{Op: "start", UUID: id}, frameBudget)
			if err != nil || !ack.OK {
				t.Fatalf("start = %+v, %v", ack, err)
			}
			defer fc.close()
			dir := filepath.Dir(paths.histDir)
			if !waitFile(filepath.Join(dir, "main-ready"), 3*time.Second) {
				t.Fatal("目标进程未就绪")
			}

			ppid := fmt.Sprintf("\nPPid:\t%d\n", ack.PID)
			var orphans []int
			for _, name := range []string{"orphan-1", "orphan-2"} {
				body, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
				if err != nil || pid <= 0 {
					t.Fatalf("无效的孙进程 PID %q", body)
				}
				status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
				if err != nil || !strings.Contains(string(status), ppid) {
					t.Fatalf("孙进程 %d 未过继给 worker %d: %v\n%s", pid, ack.PID, err, status)
				}
				orphans = append(orphans, pid)
			}
			for _, pid := range orphans {
				if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			deadline := time.Now().Add(3 * time.Second)
			for _, pid := range orphans {
				for {
					_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
					if errors.Is(err, os.ErrNotExist) {
						break
					}
					if err != nil || time.Now().After(deadline) {
						t.Fatalf("运行期未收割已退出的过继孙进程 %d: %v", pid, err)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			if ready, err := probeWorker(socket, id); err != nil || !ready.readyFor(id) {
				t.Fatalf("收割完成前主进程已退出: %+v, %v", ready, err)
			}

			if tc.name == "stop" {
				if stopped, err := killWorker(socket, id); err != nil || !stopped.OK {
					t.Fatalf("kill = %+v, %v", stopped, err)
				}
			} else if err := os.WriteFile(filepath.Join(dir, "release-main"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := fc.c.SetReadDeadline(time.Now().Add(killGrace + 3*time.Second)); err != nil {
				t.Fatal(err)
			}
			for {
				kind, body, err := fc.readFrame()
				if err != nil {
					t.Fatal(err)
				}
				if kind == ftExit {
					var exit exitMsg
					if err := json.Unmarshal(body, &exit); err != nil || exit.Reason != tc.reason ||
						exit.ExitCode == nil || *exit.ExitCode != tc.code {
						t.Fatalf("退出帧 = %s，期待原因 %q、退出码 %d: %v", body, tc.reason, tc.code, err)
					}
					break
				}
			}
			waitWorkerSocketGone(t, socket, 3*time.Second)
		})
	}
}

func TestSessionPTYResizePreservesReadDeadline(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "3")
	master, err := startSessionPTY(cmd, viewerDims{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	if err := setSessionPTYSize(master, 91, 31); err != nil {
		t.Fatal(err)
	}
	if err := master.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := master.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("调整尺寸后的空闲 PTY 读未在期限内返回: %v", err)
	}
}

func TestSessionPTYClipboardEnvironment(t *testing.T) {
	t.Setenv("DISPLAY", ":0")
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("SSH_TTY", "")
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{name: "missing", env: []string{}},
		{name: "empty", env: []string{"SSH_TTY="}},
		{name: "existing", env: []string{"SSH_TTY=/dev/pts/395"}, want: "/dev/pts/395"},
		{name: "duplicates", env: []string{"SSH_TTY=first", "SSH_TTY=", "SSH_TTY=last", "SSH_TTY="}, want: "last"},
		{name: "inherit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("/usr/bin/env", "-0")
			cmd.Dir = t.TempDir()
			if tc.env != nil {
				cmd.Env = append([]string{"DISPLAY=:0", "WAYLAND_DISPLAY=wayland-0"}, tc.env...)
			}
			master, err := startSessionPTY(cmd, viewerDims{Cols: 80, Rows: 24})
			if err != nil {
				t.Fatal(err)
			}
			defer master.Close()
			_ = master.SetReadDeadline(time.Now().Add(3 * time.Second))
			data, err := io.ReadAll(master)
			if waitErr := cmd.Wait(); waitErr != nil || err != nil && !errors.Is(err, syscall.EIO) {
				t.Fatalf("读取子进程环境: %v, %v", err, waitErr)
			}
			want := tc.want
			if want == "" {
				want = cmd.Stdin.(*os.File).Name()
			}
			var tty []string
			for _, entry := range strings.Split(string(data), "\x00") {
				if value, ok := strings.CutPrefix(entry, "SSH_TTY="); ok {
					tty = append(tty, value)
				}
			}
			if len(tty) != 1 || tty[0] != want {
				t.Fatalf("SSH_TTY = %q, want [%q]", tty, want)
			}
			for _, entry := range []string{"DISPLAY=:0", "WAYLAND_DISPLAY=wayland-0"} {
				if !bytes.Contains(data, []byte(entry+"\x00")) {
					t.Errorf("子进程缺少 %s", entry)
				}
			}
			if tc.env == nil && !bytes.Contains(data, []byte("PWD="+cmd.Dir+"\x00")) {
				t.Error("继承环境未包含 cmd.Dir 对应的 PWD")
			}
		})
	}
}

// 快照序列化不得携带 OSC 4 调色板：它会覆盖浏览器侧深/浅色主题配好的
// ANSI 16 色。正文与样式序列必须照常保留。
func TestFormatVTExcludesPalette(t *testing.T) {
	term, err := libghostty.NewTerminal(libghostty.WithSize(gridCols, gridRows))
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	term.VTWrite([]byte("\x1b[32mgreen\x1b[1;36mcyan\x1b[0m plain"))
	out, err := formatVT(term)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "\x1b]4;") {
		t.Fatalf("快照包含 OSC 4 调色板: %q", s)
	}
	if !strings.Contains(s, "green") || !strings.Contains(s, "cyan") || !strings.Contains(s, "plain") {
		t.Fatalf("快照丢失正文: %q", s)
	}
	if !regexp.MustCompile(`\x1b\[[0-9;]*m`).MatchString(s) {
		t.Fatalf("快照丢失 SGR 样式序列: %q", s)
	}
}

func TestStatusQueryPriority(t *testing.T) {
	s := &session{queryQueue: make(chan []byte, queryQueueSize),
		statusReplies: make(chan []byte, 16), viewers: make(map[*viewer]struct{})}
	grid, err := libghostty.NewTerminal(
		libghostty.WithSize(gridCols, gridRows),
		libghostty.WithProgramStatus(func(_ *libghostty.Terminal, _ libghostty.ProgramStatus) {}),
		libghostty.WithWritePty(func(_ *libghostty.Terminal, data []byte) { s.onQueryReply(data) }),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer grid.Close()
	for range queryQueueSize {
		grid.VTWrite([]byte("\x1b[c"))
	}
	if len(s.queryQueue) != queryQueueSize || len(s.statusReplies) != 0 {
		t.Fatal("DA 没有走普通队列")
	}
	s.viewers[newViewer(nil, 0)] = struct{}{}
	s.gridMu.Lock()
	grid.VTWrite([]byte(oscStatusQuery + "\a\x1b[c"))
	s.gridMu.Unlock()
	select {
	case reply := <-s.statusReplies:
		if !bytes.HasPrefix(reply, []byte(oscStatusQuery+":states=")) {
			t.Fatalf("查询应答 = %q", reply)
		}
	default:
		t.Fatal("有活跃 viewer 且普通队列满时，丢掉了能力应答")
	}
	if len(s.queryQueue) != queryQueueSize {
		t.Fatal("7501 应答占用了 DA 队列")
	}
	for i := range 17 {
		s.gridMu.Lock()
		s.onQueryReply([]byte(oscStatusQuery + ":" + strconv.Itoa(i) + "\a"))
		s.gridMu.Unlock()
	}
	for i := 1; i <= 16; i++ {
		select {
		case reply := <-s.statusReplies:
			if want := oscStatusQuery + ":" + strconv.Itoa(i) + "\a"; string(reply) != want {
				t.Fatalf("能力应答未丢旧保新: %q，预期 %q", reply, want)
			}
		default:
			t.Fatal("能力应答过早耗尽")
		}
	}
}

func TestAlternateReplayBracketedPaste(t *testing.T) {
	for _, mainPaste := range []bool{false, true} {
		for _, altPaste := range []bool{false, true} {
			t.Run(fmt.Sprintf("main=%t/alt=%t", mainPaste, altPaste), func(t *testing.T) {
				s := &session{
					grid: newSnapshotGrid(t, gridCols, gridRows), shadow: newSnapshotGrid(t, gridCols, gridRows),
					curCols: gridCols, curRows: gridRows,
				}
				mode := func(on bool) string {
					if on {
						return "\x1b[?2004h"
					}
					return "\x1b[?2004l"
				}
				main := mode(mainPaste) + strings.Repeat(strings.Repeat("m", 79)+"\r\n", wsChunk/79+2) +
					"\x1b[3;20r\x1b[?6h"
				s.grid.VTWrite([]byte(main + "\x1b[?1049h" + mode(altPaste) + "alternate"))
				s.shadow.VTWrite([]byte(main))
				active, err := s.grid.ActiveScreen()
				if err != nil || active != libghostty.ScreenAlternate {
					t.Fatalf("active screen = %v, %v", active, err)
				}
				out, _, _, _, err := s.rebuildFor(new(viewer))
				if err != nil {
					t.Fatal(err)
				}
				if len(out) <= wsChunk || bytes.Contains(out[:wsChunk], []byte("alternate")) {
					t.Fatalf("snapshot did not split main and alternate output across frames: %d bytes", len(out))
				}
				if got := bytes.HasPrefix(out, []byte("\x1b[?2004h")); got != altPaste {
					t.Fatalf("snapshot starts with 2004 enable = %t, want %t", got, altPaste)
				}
				checkMode := func(grid *libghostty.Terminal, label string, mode libghostty.Mode, want bool) {
					t.Helper()
					got, err := grid.Mode(mode)
					if err != nil || got != want {
						t.Fatalf("%s mode = %t, %v; want %t", label, got, err, want)
					}
				}
				checkMode(s.grid, "source alternate", libghostty.ModeBracketedPaste, altPaste)
				checkMode(s.shadow, "source main after rebuild", libghostty.ModeBracketedPaste, mainPaste)
				replayed := newSnapshotGrid(t, gridCols, gridRows)
				replayed.VTWrite(out[:wsChunk])
				checkMode(replayed, "first chunk", libghostty.ModeBracketedPaste, altPaste)
				replayed.VTWrite(out[wsChunk:])
				checkMode(replayed, "complete replay", libghostty.ModeBracketedPaste, altPaste)
				replayed.VTWrite([]byte("\x1b[?1049l"))
				checkMode(replayed, "main after leaving alternate", libghostty.ModeOrigin, true)
			})
		}
	}
}
