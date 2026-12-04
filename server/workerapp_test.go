package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"go.mitchellh.com/libghostty"
)

func cliTestWorker(t *testing.T, argv ...string) (paths sessionPaths, id, socket string) {
	t.Helper()
	dir := testSocketHome(t)
	return startTestCLIWorker(t, dir, dir, argv...)
}

func startTestCLIWorker(t *testing.T, dir, cwd string, argv ...string) (paths sessionPaths, id, socket string) {
	t.Helper()
	paths = sessionPaths{
		histDir: filepath.Join(dir, "history"), socketDir: filepath.Join(dir, "workers"),
		dbPath: filepath.Join(dir, dbFilename),
	}
	id = newID()
	socket = filepath.Join(paths.socketDir, id+".sock")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	defer r.Close()
	cmd := exec.Command(os.Args[0], "worker", id)
	cmd.Env = append(os.Environ(), "LIMPET_TEST_WORKER_HOME="+dir, workerConfigEnv+"=1", "TERM=xterm-256color")
	cmd.ExtraFiles = []*os.File{r}
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(socket); err == nil {
			_, _ = killWorker(socket, id)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		select {
		case err := <-exited:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(6 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
			t.Error("测试 worker 未退出")
		}
	})
	_ = r.Close()
	if err := json.NewEncoder(w).Encode(workerConfig{
		Argv: argv, Cwd: cwd, Dims: viewerDims{Cols: 140, Rows: 40}, Name: "test-cli", WaitFirstViewer: true,
	}); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		ack, err := probeWorker(socket, id)
		if err == nil && ack.OK {
			if ack.Ready == nil || *ack.Ready {
				t.Fatalf("门闩未认领，probe = %+v", ack)
			}
			return paths, id, socket
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker socket 未就绪: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitWorkerSocketGone(t *testing.T, socket string, budget time.Duration) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socket); errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("worker socket 未移除: %s", socket)
}

// serveViewerTestSession 构造只够 serveViewer 运行的最小 session（不启动 PTY）。
func serveViewerTestSession() *session {
	return &session{
		id:         newID(),
		createdAt:  time.Now(),
		viewers:    make(map[*viewer]struct{}),
		done:       make(chan struct{}),
		stop:       make(chan struct{}),
		queryQueue: make(chan []byte, 1),
	}
}

// pumpViewer 把 serveViewer 接到一对 net.Pipe 上跑，返回测试侧连接与泵退出信号。
func pumpViewer(t *testing.T) (client net.Conn, v *viewer, s *session, pumpDone chan struct{}) {
	t.Helper()
	s = serveViewerTestSession()
	server, client := net.Pipe()
	v = newViewer(newFrameConn(server), 0)
	v.dims = viewerDims{Cols: 80, Rows: 24}
	s.viewerWG.Add(1)
	pumpDone = make(chan struct{})
	go func() {
		s.serveViewer(v, handshakeAck{}, false)
		close(pumpDone)
	}()
	t.Cleanup(func() {
		// 先撤测试侧：未读完的帧（如 EXIT）让写侧立即出错返回，泵得以退出。
		_ = client.Close()
		select {
		case <-pumpDone:
		case <-time.After(3 * time.Second):
			_ = server.Close()
			<-pumpDone
			t.Error("serveViewer 未在 3s 内退出")
		}
	})
	return client, v, s, pumpDone
}

// emit 按生产侧（handleOutput）的契约入队输出：先计入积压字节，再入队。
func emit(v *viewer, data string) {
	v.queued.Add(int64(len(data)))
	v.queue <- viewerEvent{kind: ftOutput, data: []byte(data)}
}

func readFrameDeadline(c net.Conn, within time.Duration) (frameType, []byte, error) {
	_ = c.SetReadDeadline(time.Now().Add(within))
	return readFrame(c)
}

// skipPreamble 消费握手应答与 ready 帧，返回首个数据帧。
func skipPreamble(t *testing.T, c net.Conn) (frameType, []byte, error) {
	t.Helper()
	for {
		kind, body, err := readFrameDeadline(c, 3*time.Second)
		if err != nil {
			t.Fatalf("等待数据帧: %v", err)
		}
		if kind != ftHandshakeAck && kind != ftReady {
			return kind, body, err
		}
	}
}

// 验收①：连续高频小包合并成更少的 ftOutput 帧，字节无丢失、顺序一致。
// 先落一帧首包让 lastFlush 生效，随后并发实时读帧（net.Pipe 无缓冲，若等发送
// 完再读，泵会卡在写管道上，旧版无时间窗的 drain 也能把积压合并成极少帧，
// 测试就失去分辨力），主协程以 ~1ms 间隔持续发碎包，使其全部落入 16ms 合批窗口。
func TestServeViewerBatchesBurstOutput(t *testing.T) {
	client, v, _, _ := pumpViewer(t)
	emit(v, "h")
	kind, body, err := skipPreamble(t, client)
	if err != nil || kind != ftOutput || string(body) != "h" {
		t.Fatalf("首帧 = %v %q, %v", kind, body, err)
	}
	const chunks = 300
	var want strings.Builder
	for i := 0; i < chunks; i++ {
		want.WriteString("abcd")
	}
	type burstReading struct {
		out    string
		frames int
		err    error
	}
	resCh := make(chan burstReading, 1)
	go func() {
		var got strings.Builder
		frames := 0
		_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			k, b, rerr := readFrame(client)
			if rerr != nil {
				if errors.Is(rerr, os.ErrDeadlineExceeded) {
					rerr = nil // 读限超时即输出已安静（合批窗口早已结束）
				}
				resCh <- burstReading{out: got.String(), frames: frames, err: rerr}
				return
			}
			_ = client.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
			switch k {
			case ftOutput:
				got.Write(b)
				frames++
			default:
				resCh <- burstReading{out: got.String(), frames: frames, err: fmt.Errorf("意外帧 %v: %q", k, b)}
				return
			}
		}
	}()
	for i := 0; i < chunks; i++ {
		emit(v, "abcd")
		time.Sleep(time.Millisecond)
	}
	var res burstReading
	select {
	case res = <-resCh:
	case <-time.After(5 * time.Second):
		t.Fatal("并发读帧未收尾")
	}
	if res.err != nil {
		t.Fatalf("读帧失败: %v", res.err)
	}
	if res.out != want.String() {
		t.Fatalf("输出字节不一致: got %d bytes, want %d bytes", len(res.out), want.Len())
	}
	// 旧版逐包直发（drain 至多并掉排队中的相邻包）会有近 chunks 帧；
	// 16ms 时间窗合批应远低于 chunks/5。
	if res.frames >= chunks/5 {
		t.Fatalf("%d 个碎包写出了 %d 帧，未有效合批", chunks, res.frames)
	}
	if queued := v.queued.Load(); queued != 0 {
		t.Errorf("合批后 queued 未清零: %d", queued)
	}
}

// 验收②：交错的 ftOutput + ftSize + ftOutput 严格保序，尺寸不能越过前后的输出字节。
func TestServeViewerOrdersSizeBetweenOutput(t *testing.T) {
	client, v, s, _ := pumpViewer(t)
	code := 0
	s.end = exitMsg{Reason: "command-exit", ExitCode: &code}
	// 先落一帧 head，使后续输出进入合批等待；尺寸事件在等待期间到达时
	// 必须先刷出已累积字节（A），再写尺寸，随后才是 B。
	emit(v, "head")
	kind, body, err := skipPreamble(t, client)
	if err != nil || kind != ftOutput || string(body) != "head" {
		t.Fatalf("首帧 = %v %q, %v", kind, body, err)
	}
	emit(v, "A")
	v.queue <- viewerEvent{kind: ftSize, data: mustJSON(sizeMsg{Cols: 90, Rows: 30})}
	v.queue <- viewerEvent{kind: ftFullWidth, data: mustJSON(fullWidthMsg{Status: widthEnabled})}
	emit(v, "B")
	close(v.queue)

	var seg strings.Builder
	sized, enabled := false, false
	for {
		kind, body, err = readFrameDeadline(client, 3*time.Second)
		if err != nil {
			t.Fatalf("读帧失败: %v", err)
		}
		switch kind {
		case ftOutput:
			seg.Write(body)
			if !sized {
				// head 之后到尺寸之前只允许 A（可整段或碎段到达）。
				if !strings.HasPrefix("A", seg.String()) {
					t.Fatalf("尺寸帧前的输出字节越序: %q", seg.String())
				}
			} else if !enabled || !strings.HasPrefix("B", seg.String()) {
				t.Fatalf("尺寸帧后的输出字节越序: %q", seg.String())
			}
		case ftSize:
			dims, ok := decodeSize(body)
			if !ok || dims.Cols != 90 || dims.Rows != 30 {
				t.Fatalf("尺寸帧载荷 = %q", body)
			}
			if sized {
				t.Fatal("意外的第二个尺寸帧")
			}
			if seg.String() != "A" {
				t.Fatalf("尺寸帧前的输出字节 = %q, want A", seg.String())
			}
			sized = true
			seg.Reset()
		case ftFullWidth:
			if !sized || enabled || seg.Len() != 0 || string(body) != `{"status":"enabled"}` {
				t.Fatalf("全宽应答顺序或载荷错误: %q, sized=%v enabled=%v seg=%q", body, sized, enabled, seg.String())
			}
			enabled = true
		case ftExit:
			if !enabled || seg.String() != "B" {
				t.Fatalf("退出前状态不符: sized=%v seg=%q", sized, seg.String())
			}
			return
		default:
			t.Fatalf("意外帧 %v: %q", kind, body)
		}
	}
}

// 验收③：输出后立刻退出时，尾部字节与 ftExit 完整送达且不被合批窗口拖延。
func TestServeViewerFlushesTailBeforeExit(t *testing.T) {
	client, v, s, _ := pumpViewer(t)
	code := 7
	s.end = exitMsg{Reason: "command-exit", ExitCode: &code}
	// 先落一帧，使尾部输出落在合批窗口内：退出不得干等定时器。
	emit(v, "head")
	kind, body, err := skipPreamble(t, client)
	if err != nil || kind != ftOutput || string(body) != "head" {
		t.Fatalf("首帧 = %v %q, %v", kind, body, err)
	}
	emit(v, "tail")
	started := time.Now()
	close(v.queue)

	var got strings.Builder
	var exit exitMsg
	for {
		kind, body, err = readFrameDeadline(client, 2*time.Second)
		if err != nil {
			t.Fatalf("等待尾部帧与退出: %v", err)
		}
		if kind == ftExit {
			if err := json.Unmarshal(body, &exit); err != nil {
				t.Fatalf("退出帧载荷 = %q, %v", body, err)
			}
			break
		}
		if kind != ftOutput {
			t.Fatalf("意外帧 %v: %q", kind, body)
		}
		got.Write(body)
	}
	if got.String() != "tail" {
		t.Fatalf("尾部字节 = %q, want tail", got.String())
	}
	if exit.Reason != "command-exit" || exit.ExitCode == nil || *exit.ExitCode != 7 {
		t.Fatalf("退出帧 = %+v", exit)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("退出被拖延: %v", elapsed)
	}
}

// 验收③补充：合批等待期间 viewer 被丢弃（done 触发）时立即返回，不阻塞丢弃路径。
func TestServeViewerDroppedDuringBatchWait(t *testing.T) {
	client, v, _, pumpDone := pumpViewer(t)
	// 先落一帧使后续输出进入合批等待，再触发丢弃。
	emit(v, "head")
	kind, body, err := skipPreamble(t, client)
	if err != nil || kind != ftOutput || string(body) != "head" {
		t.Fatalf("首帧 = %v %q, %v", kind, body, err)
	}
	emit(v, "burst")
	v.closeWith(4001, "too slow")
	started := time.Now()
	// DETACH 是尽力而为：readViewer 在 closed 置位后退出并关闭连接，可能与
	// 输出泵的 DETACH 写入竞争。收到则校验，EOF 也算符合契约——关键是泵不阻塞、及时退出。
	for {
		kind, body, err = readFrameDeadline(client, 3*time.Second)
		if err != nil {
			break
		}
		if kind == ftDetach {
			var dm detachMsg
			if err := json.Unmarshal(body, &dm); err != nil || dm.Code != 4001 {
				t.Fatalf("DETACH 载荷 = %q, %v", body, err)
			}
			break
		}
	}
	select {
	case <-pumpDone:
	case <-time.After(2 * time.Second):
		t.Fatal("丢弃后 serveViewer 未及时退出")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("丢弃路径被拖延: %v", elapsed)
	}
}

func TestCLIWorkerGate(t *testing.T) {
	for _, op := range []string{"kill", "timeout", "failed-start"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			paths, id, socket := cliTestWorker(t, "/missing-limpet-test-command")
			fc, ack, err := attachWorker(socket, id)
			if err != nil || ack.OK {
				t.Fatalf("未认领的 worker 接受普通 attach: %+v %v", ack, err)
			}
			_ = fc.close()
			switch op {
			case "kill":
				// A partial handshake must not delay a concurrent probe or kill.
				c, err := net.Dial("unix", socket)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				_, _ = c.Write([]byte{byte(ftHandshake)})
				if ack, err := probeWorker(socket, id); err != nil || ack.readyFor(id) {
					t.Fatalf("等待期 probe = %+v, %v", ack, err)
				}
				if ack, err := killWorker(socket, id); err != nil || !ack.OK {
					t.Fatalf("等待期 kill = %+v, %v", ack, err)
				}
			case "failed-start":
				fc, ack, err := openWorker(socket, handshakeReq{Op: "start", UUID: id}, frameBudget)
				if err != nil || ack.OK || !strings.Contains(ack.Reason, "启动") {
					t.Fatalf("失败命令的握手 = %+v, %v", ack, err)
				}
				_ = fc.close()
			}
			waitWorkerSocketGone(t, socket, firstViewerWait+time.Second)
			// spec 011：启动前终止 / 失败退出不遗留任何历史文件（也不再预创建）。
			for _, ext := range []string{".log", ".meta", ".vt.gz", ".txt.gz"} {
				if _, err := os.Stat(filepath.Join(paths.histDir, id+ext)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("启动前退出后遗留 %s: %v", ext, err)
				}
			}
		})
	}
}

func TestCLIWorkerOutputAndExit(t *testing.T) {
	for _, tc := range []struct {
		name, script, out string
		code              int
		// archive 是归档快照（.vt.gz 与 .txt.gz）里应出现的可见文本。
		// 零输出用例（noArchive）退出后不得遗留任何历史文件。
		noArchive bool
		archive   []string
	}{
		{"exit0", "printf done", "done", 0, false, []string{"done"}},
		{"exit42", "printf done; exit 42", "done", 42, false, []string{"done"}},
		{"signal", "printf done; kill -TERM $$", "done", 128 + int(syscall.SIGTERM), false, []string{"done"}},
		{"orphan", `setsid /bin/sh -c 'trap "" HUP TERM; : > ready; exec sleep 25' & while [ ! -f ready ]; do sleep .01; done; printf done; exit 42`, "done", 42, false, []string{"done"}},
		// \x1b[7;9R 会被终端解析消费，实时流断言原始字节，归档只含可见结果。
		{"query", "stty raw -echo; stty size; printf '\\033[6n'; x=$(dd bs=1 count=6 2>/dev/null); printf '<%s>' \"$x\"", "<\x1b[7;9R>", 0, false, []string{"<>", "40 140"}},
		{"noout", "true", "", 0, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			paths, id, socket := cliTestWorker(t, "/bin/sh", "-c", tc.script)
			fc, ack, err := openWorker(socket, handshakeReq{Op: "start", UUID: id}, frameBudget)
			if err != nil || !ack.OK {
				t.Fatalf("start = %+v, %v", ack, err)
			}
			defer fc.close()
			_ = fc.c.SetReadDeadline(time.Now().Add(5 * time.Second))
			kind, body, err := fc.readFrame()
			if err != nil || kind != ftReady {
				t.Fatalf("start 后首帧 = %v, %v", kind, err)
			}
			// 初始尺寸经 ftReady 帧校验（spec 011 后不再有 .meta 的 S 记录）。
			if dims, ok := decodeSize(body); !ok || dims != (sizeMsg{Cols: 140, Rows: 40, FullWidth: true}) {
				t.Fatalf("ready 尺寸 = %q", body)
			}

			var output strings.Builder
			replied := false
			for {
				kind, body, err := fc.readFrame()
				if err != nil {
					t.Fatal(err)
				}
				if kind == ftExit {
					var exit exitMsg
					if err := json.Unmarshal(body, &exit); err != nil || exit.Reason != "command-exit" ||
						exit.ExitCode == nil || *exit.ExitCode != tc.code {
						t.Fatalf("退出帧 = %s, %v", body, err)
					}
					break
				}
				if kind != ftOutput {
					t.Fatalf("意外输出帧 %v", kind)
				}
				output.Write(body)
				if tc.name == "query" && !replied && strings.Contains(output.String(), "\x1b[6n") {
					// A distinguishable real viewer response must be the first reply.
					if err := fc.writeFrame(ftInput, []byte("\x1b[7;9R")); err != nil {
						t.Fatal(err)
					}
					replied = true
				}
			}
			if !strings.Contains(output.String(), tc.out) || (tc.name == "query" && !strings.Contains(output.String(), "40 140")) {
				t.Fatalf("输出 = %q，期待 %q", output.String(), tc.out)
			}
			waitWorkerSocketGone(t, socket, 3*time.Second)
			// socket 已消失：退出必落盘已完成（或确认零输出不落盘），冷读取归档核验。
			if tc.noArchive {
				for _, ext := range []string{".log", ".meta", ".vt.gz", ".txt.gz"} {
					if _, err := os.Stat(filepath.Join(paths.histDir, id+ext)); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("零输出会话遗留 %s: %v", ext, err)
					}
				}
			} else {
				txt := readArchive(t, paths.histDir, id, ".txt.gz")
				if strings.ContainsRune(string(txt), '\x1b') {
					t.Errorf("纯文本快照含转义序列: %q", txt)
				}
				vt := readArchive(t, paths.histDir, id, ".vt.gz")
				if strings.Contains(string(vt), "\x1b]4;") {
					t.Error("VT 快照含 OSC 4 调色板")
				}
				for _, want := range tc.archive {
					if !strings.Contains(string(txt), want) || !strings.Contains(string(vt), want) {
						t.Errorf("归档缺少可见内容 %q：txt=%q", want, txt)
					}
				}
			}
			for _, ext := range []string{".log", ".meta"} {
				if _, err := os.Stat(filepath.Join(paths.histDir, id+ext)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("会话退出后遗留 %s: %v", ext, err)
				}
			}
			if _, _, err := fc.readFrame(); !errors.Is(err, io.EOF) {
				t.Fatalf("EXIT 后 socket 应关闭，收到 %v", err)
			}
		})
	}
}

func TestCLIWorkerActiveSize(t *testing.T) {
	_, id, socket := cliTestWorker(t, "/bin/sh", "-c",
		"trap 'stty size' WINCH; while :; do if read line; then stty size; fi; done")
	fc, ack, err := openWorker(socket, handshakeReq{Op: "start", UUID: id}, frameBudget)
	if err != nil || !ack.OK {
		t.Fatalf("start = %+v, %v", ack, err)
	}
	defer fc.close()
	_ = fc.c.SetReadDeadline(time.Now().Add(frameBudget))
	if typ, _, err := fc.readFrame(); err != nil || typ != ftReady {
		t.Fatalf("ready = %v, %v", typ, err)
	}
	waitOutput := func(want string) {
		t.Helper()
		var b strings.Builder
		for !strings.Contains(b.String(), want) {
			kind, body, err := fc.readFrame()
			if err != nil {
				t.Fatalf("等待 %q，已见 %q，帧 %v，错误 %v", want, b.String(), kind, err)
			}
			switch kind {
			case ftOutput:
				b.Write(body)
			case ftSize:
				_, ok := decodeSize(body)
				if !ok {
					t.Fatalf("无效尺寸通知 %q", body)
				}
			default:
				t.Fatalf("等待 %q 时收到意外帧 %v", want, kind)
			}
		}
	}
	send := func(c *frameConn, typ frameType, data []byte) {
		t.Helper()
		if err := c.writeFrame(typ, data); err != nil {
			t.Fatal(err)
		}
	}
	send(fc, ftInput, []byte("\n"))
	waitOutput("40 140")
	send(fc, ftResize, []byte(`{}`))
	send(fc, ftResize, []byte(`{"cols":0,"rows":null}`))
	send(fc, ftResize, mustJSON(resizeMsg{Cols: 110, Rows: 31}))
	waitOutput("31 110")
	peer, ack, err := attachWorker(socket, id)
	if err != nil || !ack.OK {
		t.Fatalf("attach = %+v, %v", ack, err)
	}
	defer peer.close()
	// An undeclared legacy viewer still becomes the owner as in Spec 006.
	send(peer, ftInput, []byte("\n"))
	waitOutput("31 110")
	send(peer, ftResize, mustJSON(resizeMsg{Cols: 105, Rows: 32}))
	waitOutput("32 105")
	// Clearing the active viewer keeps the current grid. Its later input leaves the CLI owner intact.
	send(peer, ftResize, mustJSON(resizeMsg{}))
	send(peer, ftInput, []byte("\n"))
	waitOutput("32 105")
	send(fc, ftInput, []byte("\n"))
	waitOutput("31 110")
	send(peer, ftInput, []byte("\n"))
	waitOutput("31 110")
	send(fc, ftResize, mustJSON(resizeMsg{Cols: 115, Rows: 33}))
	waitOutput("33 115")

	send(peer, ftResize, mustJSON(resizeMsg{Cols: 51, Rows: 36}))
	send(fc, ftInput, []byte("\n"))
	waitOutput("33 115")
	send(peer, ftInput, []byte("\n"))
	waitOutput("36 51")

	// The peer restores the wider CLI size and then gives up its ownership.
	send(peer, ftResize, mustJSON(resizeMsg{Restore: true}))
	waitOutput("33 115")
	send(fc, ftInput, []byte("\n"))
	waitOutput("33 115")
	send(peer, ftResize, mustJSON(resizeMsg{Restore: true}))
	send(peer, ftInput, []byte("\n"))
	waitOutput("33 115")
	// No CLI input before this resize: the locked peer must have left it as owner.
	send(fc, ftResize, mustJSON(resizeMsg{Cols: 125, Rows: 34}))
	waitOutput("34 125")
}

func TestIsTerminalReportOnly(t *testing.T) {
	reports := []string{
		"\x1b[?0u",
		"\x1b[?5u",
		"\x1b[?62;22c",
		"\x1b[>1;10;0c",
		"\x1b[?2026;2$y",
		"\x1b[7;9R",
		"\x1b[0n",
		"\x1b[4;600;800t",
		"\x1b[6;16;8t",
		"\x1b]11;rgb:1212/1414/1717\x07",
		"\x1b]10;rgb:e6e6/eaea/f0f0\x1b\\",
		"\x1b[I",
		"\x1b[O",
		"\x1bP>|ghostty\x1b\\",
		"\x1b_Gi=1;OK\x1b\\",
		"\x1b[?5u\x1b[?2026;2$y",
	}
	for _, in := range reports {
		if !isTerminalReportOnly([]byte(in)) {
			t.Errorf("isTerminalReportOnly(%q) = false, want true", in)
		}
	}

	userInputs := []string{
		"",
		"a",
		"\r",
		"\n",
		"\x1b",
		"\x1b[A",
		"\x1b[13u",
		"\x1b[97;5u",
		"\x1b[<0;10;5M",
		"\x1b[200~hello\x1b[201~",
		"\x1b[?5ua",
	}
	for _, in := range userInputs {
		if isTerminalReportOnly([]byte(in)) {
			t.Errorf("isTerminalReportOnly(%q) = true, want false", in)
		}
	}
}

func TestTerminalReportDoesNotPingPongSize(t *testing.T) {
	// REPORT 与随后的 stty size 之间隔一个合批窗口：输出泵会把窗口内到达的
	// 连续碎包合并成一帧，紧邻的两个输出不再保证分属两帧。
	_, id, socket := cliTestWorker(t, "/bin/sh", "-c",
		"trap 'stty size' WINCH; stty -echo; printf 'READY\\n'; chunk=$(stty -icanon min 1 time 0; dd bs=64 count=1 2>/dev/null | tr '\\033' 'E'); stty icanon; printf 'REPORT:%s\\n' \"$chunk\"; sleep 0.1; stty size; while :; do if IFS= read -r line; then stty size; fi; done")
	fc, ack, err := openWorker(socket, handshakeReq{Op: "start", UUID: id}, frameBudget)
	if err != nil || !ack.OK {
		t.Fatalf("start = %+v, %v", ack, err)
	}
	defer fc.close()
	_ = fc.c.SetReadDeadline(time.Now().Add(frameBudget))
	if typ, _, err := fc.readFrame(); err != nil || typ != ftReady {
		t.Fatalf("ready = %v, %v", typ, err)
	}
	waitOutput := func(want string) {
		t.Helper()
		var b strings.Builder
		for !strings.Contains(b.String(), want) {
			kind, body, err := fc.readFrame()
			if err != nil {
				t.Fatalf("等待 %q，已见 %q，帧 %v，错误 %v", want, b.String(), kind, err)
			}
			switch kind {
			case ftOutput:
				b.Write(body)
			case ftSize:
			default:
				t.Fatalf("等待 %q 时收到意外帧 %v", want, kind)
			}
		}
	}
	send := func(c *frameConn, typ frameType, data []byte) {
		t.Helper()
		if err := c.writeFrame(typ, data); err != nil {
			t.Fatal(err)
		}
	}

	waitOutput("READY")
	peer, ack, err := attachWorker(socket, id)
	if err != nil || !ack.OK {
		t.Fatalf("attach = %+v, %v", ack, err)
	}
	defer peer.close()

	send(peer, ftResize, mustJSON(resizeMsg{Cols: 184, Rows: 62}))
	send(peer, ftInput, []byte("\x1b[?5u"))
	waitOutput("REPORT:E[?5u")
	waitOutput("40 140")

	// fc remains owner without re-sending input; its resize takes effect immediately.
	send(fc, ftResize, mustJSON(resizeMsg{Cols: 110, Rows: 31}))
	waitOutput("31 110")

	// Real user input from peer still promotes peer's size.
	send(peer, ftInput, []byte("x\n"))
	waitOutput("62 184")
}

func TestViewerStatusReplies(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if err := reader.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	grid, err := libghostty.NewTerminal(libghostty.WithSize(gridCols, gridRows), libghostty.WithContinuationMaxBytes(1<<20))
	if err != nil {
		t.Fatal(err)
	}
	defer grid.Close()
	shadow, err := libghostty.NewTerminal(libghostty.WithSize(gridCols, gridRows))
	if err != nil {
		t.Fatal(err)
	}
	defer shadow.Close()
	s := serveViewerTestSession()
	s.grid, s.shadow, s.ptmx, s.cli = grid, shadow, writer, true
	owner := newViewer(nil, 0)
	s.owner = owner
	worker, client := net.Pipe()
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	v := newViewer(newFrameConn(worker), 1<<62)
	if !s.addViewer(v) {
		t.Fatal("接入失败")
	}
	const prefix = "\x1b]750"
	s.handleOutput([]byte(prefix))
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		s.serveViewer(v, handshakeAck{OK: true}, true)
	}()
	defer func() {
		_ = client.Close()
		<-finished
	}()
	read := func(expected frameType) []byte {
		t.Helper()
		kind, data, err := readFrame(client)
		if err != nil || kind != expected {
			t.Fatalf("读帧 %v %q: %v，预期 %v", kind, data, err, expected)
		}
		return data
	}
	send := func(data string) {
		t.Helper()
		if err := writeFrame(client, ftInput, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	expectInput := func(want string) {
		t.Helper()
		got := make([]byte, len(want))
		if _, err := io.ReadFull(reader, got); err != nil || string(got) != want {
			t.Fatalf("PTY 输入 = %q, %v，预期 %q", got, err, want)
		}
	}
	read(ftHandshakeAck)
	read(ftReady)
	for {
		if data := read(ftOutput); string(data) == prefix {
			break
		}
	}
	if data := read(ftLive); len(data) != 0 {
		t.Fatalf("live 帧载荷 = %q", data)
	}
	s.handleOutput([]byte("1;?\x1b"))
	read(ftOutput)
	if v.queryUntil.Load() != nil {
		t.Fatal("未结束的 ST 打开了窗口")
	}
	s.handleOutput([]byte("\\"))
	read(ftOutput)
	if v.queryUntil.Load() == nil || owner.queryUntil.Load() != nil {
		t.Fatal("查询窗口没有按 viewer 隔离，或重建 continuation 丢失")
	}
	const da = "\x1b[?1;2c"
	send(oscStatusQuery + "\a" + da)
	expectInput(da)
	send(oscStatusQuery + ":states=working\x1b")
	send("\\" + da)
	expectInput(da)
	s.inputMu.Lock()
	if s.owner != owner {
		t.Error("仅含查询应答与 DA 的输入晋升了 owner")
	}
	s.inputMu.Unlock()
	send(oscStatusQuery + ":states=idle\aX")
	expectInput("X")
	s.inputMu.Lock()
	if s.owner != v {
		t.Error("应答中夹带的按键未晋升 owner")
	}
	s.inputMu.Unlock()

	// The next frame is only partially decoded at the deadline. Esc must
	// reach PTY before the rest of that frame arrives, without corrupting it.
	send("\x1b")
	if _, err := client.Write([]byte{byte(ftInput), 0}); err != nil {
		t.Fatal(err)
	}
	expectInput("\x1b")
	if _, err := client.Write([]byte{0, 0, 1, 'y'}); err != nil {
		t.Fatal(err)
	}
	expectInput("y")
	// Hold the first PTY write after the filter has accepted a trailing
	// Esc. The next frame and the elapsed timeout can both be handled as
	// soon as the same input pump becomes available, in wire order.
	func() {
		s.inputMu.Lock()
		defer s.inputMu.Unlock()
		send("Q\x1b")
		send("z")
		time.Sleep(oscReplyTimeout + 10*time.Millisecond)
	}()
	expectInput("Q\x1bz")
	send("\x1b]7501;state=working\a")
	expectInput("\x1b]7501;state=working\a")
	s.handleOutput([]byte("\x1b]7501;state=done\a"))
	if got := read(ftOutput); string(got) != "\x1b]7501;state=done\a" {
		t.Fatalf("程序状态输出未原样下发: %q", got)
	}
}

func TestAttachClipboardContinuationAndLiveOutput(t *testing.T) {
	grid, err := libghostty.NewTerminal(libghostty.WithSize(gridCols, gridRows), libghostty.WithContinuationMaxBytes(1<<20))
	if err != nil {
		t.Fatal(err)
	}
	defer grid.Close()
	shadow, err := libghostty.NewTerminal(libghostty.WithSize(gridCols, gridRows))
	if err != nil {
		t.Fatal(err)
	}
	defer shadow.Close()
	s := serveViewerTestSession()
	s.grid, s.shadow = grid, shadow
	s.handleOutput([]byte("snapshot\x1b]52;c;QQ==\a\x1b]52;c;Qg==\x1b\\\x1b]52;c;SGVs"))
	worker, client := net.Pipe()
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	v := newViewer(newFrameConn(worker), 1<<62)
	if !s.addViewer(v) {
		t.Fatal("接入失败")
	}
	done := make(chan struct{})
	go func() {
		s.serveViewer(v, handshakeAck{OK: true}, true)
		close(done)
	}()
	defer func() {
		_ = client.Close()
		<-done
	}()
	if kind, _, err := readFrame(client); err != nil || kind != ftHandshakeAck {
		t.Fatalf("握手 = %v, %v", kind, err)
	}
	out, err := os.CreateTemp(t.TempDir(), "attach")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	ready := make(chan struct{})
	result := make(chan cliViewerResult, 1)
	go func() {
		term := cliTerminal{out: out}
		result <- term.readOutput(newFrameConn(client), true, ready)
	}()
	select {
	case <-ready:
	case failed := <-result:
		t.Fatalf("本地接入失败: %v", failed.err)
	case <-time.After(3 * time.Second):
		t.Fatal("等待本地接入 ready 超时")
	}
	live := "\x1b]52;c;" + strings.Repeat("YWFh", 33_333) + "\a"
	s.handleOutput([]byte("bG8=\a"))
	for i := 0; i < len(live); i += wsChunk {
		s.handleOutput([]byte(live[i:min(i+wsChunk, len(live))]))
	}
	code := 0
	s.end = exitMsg{Reason: "command-exit", ExitCode: &code}
	close(v.queue)
	if got := <-result; got.err != nil || got.code != 0 {
		t.Fatalf("读取本地终端失败: %+v", got)
	}
	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	replay, ok := strings.CutSuffix(string(data), live)
	if !ok || !strings.Contains(replay, "snapshot") || strings.Contains(replay, "\x1b]52;") ||
		!strings.HasSuffix(replay, "\x1b]7599;c;SGVsbG8=\a") {
		t.Fatalf("本地输出没有保留快照和中和后的续接，或实时 OSC 52 未原样到达（共 %d 字节）", len(data))
	}
}

func TestStatusReplyBoundaries(t *testing.T) {
	now := time.Now()
	open, expired := now.Add(oscQueryWindow), now.Add(-time.Millisecond)
	overflow := oscStatusQuery + ":" + strings.Repeat("x", oscReplyLimit) + "\a"
	for _, trial := range []struct {
		name, data, want string
		until            *time.Time
	}{
		{"unexpected", oscStatusQuery + "\a", oscStatusQuery + "\a", nil},
		{"expired", oscStatusQuery + "\a", oscStatusQuery + "\a", &expired},
		{"mismatch", "\x1b]7500;?\a", "\x1b]7500;?\a", &open},
		{"state", "\x1b]7501;state=idle\a", "\x1b]7501;state=idle\a", &open},
		{"oversize", overflow, overflow, &open},
		{"bareST", oscStatusQuery + "\x1b\\", "", &open},
		{"bareBEL", oscStatusQuery + "\a", "", &open},
	} {
		t.Run(trial.name, func(t *testing.T) {
			var filter oscReplyFilter
			got := filter.filter([]byte(trial.data), now, trial.until)
			if string(got) != trial.want || len(filter.candidate) != 0 {
				t.Fatalf("应答剥离 = %q，残片 %q，预期 %q", got, filter.candidate, trial.want)
			}
		})
	}
}

func TestWorkerRestoreWidth(t *testing.T) {
	wide := viewerDims{140, 40}
	narrow := viewerDims{42, 30}
	mid := viewerDims{72, 20}
	defaultSize := viewerDims{gridCols, gridRows}
	restore := resizeMsg{Restore: true}
	for _, tc := range []struct {
		name  string
		start viewerDims // zero uses the Web default
		run   func(*testing.T, *session, func(viewerDims) widthTestViewer)
	}{
		{"online before history", wide, func(t *testing.T, s *session, attach func(viewerDims) widthTestViewer) {
			attach(viewerDims{120, 35})
			desktop := attach(viewerDims{120, 38})
			attach(viewerDims{160, 48}).resize(resizeMsg{})
			attach(viewerDims{150, 45}).disconnect()
			phone := attach(narrow)
			phone.input()
			checkWorkerSize(t, s, narrow, wide)
			desktop.sizes()
			phone.sizes()
			phone.resize(restore)
			want := viewerDims{120, 38}
			checkWorkerSize(t, s, want, want)
			for _, v := range []widthTestViewer{desktop, phone} {
				if got := v.sizes(); len(got) != 1 || got[0] != want {
					t.Fatalf("size notices = %v, want [%v]", got, want)
				}
			}
			phone.resize(restore)
			phone.input()
			checkWorkerSize(t, s, want, want)
			s.inputMu.Lock()
			owner := s.owner
			s.inputMu.Unlock()
			if owner == phone.viewer || len(phone.sizes()) != 0 {
				t.Fatal("locked viewer became owner or emitted extra size")
			}
		}},
		{"disconnected desktop and latest wide size", wide, func(t *testing.T, s *session, attach func(viewerDims) widthTestViewer) {
			pc := attach(viewerDims{160, 48})
			pc.input()
			checkWorkerSize(t, s, viewerDims{160, 48}, viewerDims{160, 48})
			want := viewerDims{120, 40}
			pc.resize(resizeMsg{Cols: want.Cols, Rows: want.Rows})
			checkWorkerSize(t, s, want, want)
			pc.disconnect()
			phone := attach(narrow)
			phone.input()
			checkWorkerSize(t, s, narrow, want)
			phone.resize(resizeMsg{Cols: mid.Cols, Rows: mid.Rows, Restore: true})
			checkWorkerSize(t, s, mid, want)
			phone.resize(resizeMsg{})
			checkWorkerSize(t, s, mid, want)
			phone.resize(restore)
			checkWorkerSize(t, s, want, want)
		}},
		{"web startup default", viewerDims{}, func(t *testing.T, s *session, attach func(viewerDims) widthTestViewer) {
			checkWorkerSize(t, s, defaultSize, defaultSize)
			phone := attach(narrow)
			phone.input()
			checkWorkerSize(t, s, narrow, defaultSize)
			phone.resize(restore)
			checkWorkerSize(t, s, defaultSize, defaultSize)
		}},
		{"narrow online fallback and memory", viewerDims{60, 30}, func(t *testing.T, s *session, attach func(viewerDims) widthTestViewer) {
			start := viewerDims{60, 30}
			attach(mid)
			phone := attach(narrow)
			phone.input()
			checkWorkerSize(t, s, narrow, start)
			phone.resize(restore)
			checkWorkerSize(t, s, start, start)
			phone.resize(restore)
			checkWorkerSize(t, s, mid, mid)
		}},
		{"no shrink from current size", wide, func(t *testing.T, s *session, attach func(viewerDims) widthTestViewer) {
			attach(viewerDims{90, 60})
			v := attach(wide)
			v.resize(restore)
			v.resize(restore)
			checkWorkerSize(t, s, wide, wide)
			if len(v.sizes()) != 0 {
				t.Fatal("idempotent restore emitted a size notice")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, attach := widthTestSession(t, tc.start)
			tc.run(t, s, attach)
		})
	}
	for _, oldDims := range []viewerDims{narrow, {90, 30}} {
		t.Run(fmt.Sprintf("late input at %d columns", oldDims.Cols), func(t *testing.T) {
			s, attach := widthTestSession(t, wide)
			if oldDims == narrow {
				mobile := attach(narrow)
				mobile.input()
				mobile.disconnect()
			}
			old := attach(oldDims)
			attach(viewerDims{}).resize(restore)
			checkWorkerSize(t, s, wide, wide)
			// Release the old input after the new connection restored, then
			// deliver the old connection's queued restore in FIFO order.
			old.input()
			want := wide
			if oldDims.Cols >= gridCols {
				want = oldDims
			}
			checkWorkerSize(t, s, oldDims, want)
			old.resize(restore)
			checkWorkerSize(t, s, want, want)
			old.input()
			checkWorkerSize(t, s, want, want)
		})
	}
}

func TestWorkerFullWidth(t *testing.T) {
	phoneSize := viewerDims{42, 30}
	for _, tc := range []struct {
		name       string
		start      viewerDims
		online     viewerDims
		fit        viewerDims
		shrink     bool
		want       viewerDims
		wantStatus string
	}{
		{"new web session with undeclared peer", viewerDims{}, viewerDims{}, phoneSize, false, viewerDims{120, 30}, widthEnabled},
		{"single narrow viewer after typing", viewerDims{42, 28}, viewerDims{}, phoneSize, true, viewerDims{120, 30}, widthEnabled},
		{"desktop split", viewerDims{100, 35}, viewerDims{}, viewerDims{100, 25}, false, viewerDims{120, 35}, widthEnabled},
		{"online over history", viewerDims{240, 40}, viewerDims{200, 50}, phoneSize, true, viewerDims{200, 50}, widthEnabled},
		{"current over narrower online", viewerDims{200, 40}, viewerDims{100, 50}, viewerDims{160, 30}, false, viewerDims{200, 40}, widthEnabled},
		{"history capped", viewerDims{240, 40}, viewerDims{}, phoneSize, true, viewerDims{160, 40}, widthEnabled},
		{"current uncapped", viewerDims{240, 40}, viewerDims{}, phoneSize, false, viewerDims{240, 40}, widthEnabled},
		{"online narrow without history", viewerDims{70, 28}, viewerDims{70, 28}, phoneSize, true, viewerDims{70, 28}, widthEnabled},
		{"online narrow with history", viewerDims{140, 40}, viewerDims{70, 28}, phoneSize, true, viewerDims{140, 40}, widthEnabled},
		{"history ties fallback", viewerDims{120, 24}, viewerDims{}, phoneSize, true, viewerDims{120, 24}, widthEnabled},
		{"already widest", viewerDims{160, 40}, viewerDims{100, 35}, viewerDims{160, 30}, false, viewerDims{160, 40}, widthWidest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, attach := widthTestSession(t, tc.start)
			attach(tc.online)
			phone := attach(tc.fit)
			if tc.shrink {
				phone.input()
			} else if tc.wantStatus == widthWidest {
				phone.input()
				phone.resize(resizeMsg{Cols: tc.start.Cols, Rows: tc.start.Rows})
			}
			phone.sizes()
			phone.resize(resizeMsg{FullWidth: true, FitCols: tc.fit.Cols, FitRows: tc.fit.Rows})
			phone.expectWidthStatus(t, tc.wantStatus)
			checkWorkerSize(t, s, tc.want, tc.want)
			s.inputMu.Lock()
			locked, owner := phone.locked, s.owner
			s.inputMu.Unlock()
			if tc.wantStatus == widthEnabled && (!locked || owner == phone.viewer) ||
				tc.wantStatus == widthWidest && (locked || owner != phone.viewer) {
				t.Fatalf("status %s: locked=%v, requester is owner=%v", tc.wantStatus, locked, owner == phone.viewer)
			}
		})
	}
}

func TestWorkerExpandOnlyAndImmediate(t *testing.T) {
	s, attach := widthTestSession(t, viewerDims{120, 35})
	cli := attach(viewerDims{120, 35})
	cli.input()
	wider := attach(viewerDims{200, 40})
	phone := attach(viewerDims{42, 30})
	phone.resize(resizeMsg{Cols: 150, Rows: 30, ExpandOnly: true})
	checkWorkerSize(t, s, viewerDims{120, 35}, viewerDims{120, 35})
	phone.resize(resizeMsg{})
	phone.resize(resizeMsg{Cols: 150, Rows: 30, ExpandOnly: true})
	phone.expectWidthStatus(t, widthEnabled)
	checkWorkerSize(t, s, viewerDims{120, 35}, viewerDims{120, 35})

	cli.resize(resizeMsg{Cols: 200, Rows: 40})
	phone.resize(resizeMsg{Cols: 150, Rows: 30, ExpandOnly: true})
	phone.expectWidthStatus(t, widthEnabled)
	checkWorkerSize(t, s, viewerDims{200, 40}, viewerDims{200, 40})
	wider.disconnect()
	phone.resize(resizeMsg{Cols: 220, Rows: 45, ExpandOnly: true})
	phone.expectWidthStatus(t, widthExited)
	checkWorkerSize(t, s, viewerDims{220, 45}, viewerDims{220, 45})
	cli.resize(resizeMsg{Cols: 205, Rows: 42})
	checkWorkerSize(t, s, viewerDims{205, 42}, viewerDims{205, 42})

	newPhone := attach(viewerDims{})
	newPhone.resize(resizeMsg{Cols: 42, Rows: 30, Immediate: true})
	checkWorkerSize(t, s, viewerDims{42, 30}, viewerDims{205, 42})
	cli.resize(resizeMsg{Cols: 210, Rows: 44})
	checkWorkerSize(t, s, viewerDims{42, 30}, viewerDims{205, 42})
	newPhone.resize(resizeMsg{Cols: 50, Rows: 32})
	checkWorkerSize(t, s, viewerDims{50, 32}, viewerDims{205, 42})
}

type widthTestViewer struct {
	*viewer
	send       func(frameType, []byte)
	disconnect func()
}

func (v widthTestViewer) resize(msg resizeMsg) { v.send(ftResize, mustJSON(msg)) }

func (v widthTestViewer) input() { v.send(ftInput, []byte("x")) }

func (v widthTestViewer) expectWidthStatus(t *testing.T, want string) {
	t.Helper()
	for len(v.queue) > 0 {
		event := <-v.queue
		if event.kind != ftFullWidth {
			continue
		}
		if string(event.data) != string(mustJSON(fullWidthMsg{Status: want})) {
			t.Fatalf("full width response = %s, want %s", event.data, want)
		}
		return
	}
	t.Fatalf("no full width response, want %s", want)
}

func (v widthTestViewer) sizes() []viewerDims {
	var sizes []viewerDims
	for len(v.queue) > 0 {
		if event := <-v.queue; event.kind == ftSize {
			size, _ := decodeSize(event.data)
			sizes = append(sizes, viewerDims{size.Cols, size.Rows})
		}
	}
	return sizes
}

func widthTestSession(t *testing.T, dims viewerDims) (*session, func(viewerDims) widthTestViewer) {
	t.Helper()
	dir := t.TempDir()
	var config *workerConfig
	if dims.valid() {
		config = &workerConfig{Argv: []string{"/bin/sleep", "30"}, Cwd: dir, Dims: dims, WaitFirstViewer: true}
	} else {
		t.Setenv("SHELL", "/bin/sh")
	}
	s, err := startSession(sessionPaths{histDir: dir, socketDir: dir, dbPath: filepath.Join(dir, dbFilename)},
		newID(), config, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.shutdown)
	attach := func(dims viewerDims) widthTestViewer {
		t.Helper()
		worker, client := net.Pipe()
		v := newViewer(newFrameConn(worker), 0)
		if !s.addViewer(v) {
			t.Fatal("viewer not added")
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.readViewer(v)
		}()
		disconnect := func() {
			_ = client.Close()
			<-done
		}
		t.Cleanup(func() {
			disconnect()
			s.removeViewer(v)
			s.viewerWG.Done()
		})
		send := func(kind frameType, data []byte) {
			t.Helper()
			_ = client.SetWriteDeadline(time.Now().Add(3 * time.Second))
			if err := writeFrame(client, kind, data); err != nil {
				t.Fatal(err)
			}
			// The decoder cannot read the second fence until readViewer has
			// processed the test frame and accepted the first fence.
			for range 2 {
				if err := writeFrame(client, ftSize, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
		peer := widthTestViewer{v, send, disconnect}
		if dims.valid() {
			peer.resize(resizeMsg{Cols: dims.Cols, Rows: dims.Rows})
		}
		return peer
	}
	return s, attach
}

func checkWorkerSize(t *testing.T, s *session, want, wide viewerDims) {
	t.Helper()
	s.gridMu.Lock()
	defer s.gridMu.Unlock()
	size, err := pty.GetsizeFull(s.ptmx)
	if err != nil || size.Cols != want.Cols || size.Rows != want.Rows ||
		s.curCols != want.Cols || s.curRows != want.Rows || s.wideDims != wide {
		t.Fatalf("PTY %v (%v), grid %d×%d, memory %v; want %v, memory %v",
			size, err, s.curCols, s.curRows, s.wideDims, want, wide)
	}
}
