package main

// worker 侧的会话：PTY、libghostty 双网格、录制与 N 个 viewer（多视图，spec 004）。
// 本文件运行在 worker 进程里（`limpet-server worker <uuid>`），进程退出即会话终结。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/creack/pty"
	"go.mitchellh.com/libghostty"
)

const (
	gridCols, gridRows = 80, 24
	queryQueueSize     = 64
	fullWidthMinCols   = 120
	fullWidthMaxCols   = 160
)

// viewer 是一个接入的渲染器：连接、有界实时流队列、申报窗口尺寸与切点。
type viewer struct {
	conn      *frameConn
	queue     chan viewerEvent
	dims      viewerDims   // 申报的窗口尺寸（跟随输入者的晋升依据）
	locked    bool         // 只发送输入，不参与尺寸晋升（inputMu）
	cutOffset atomic.Int64 // 重建覆盖到的流偏移；实时流从此之后接上
	queued    atomic.Int64 // 队列里积压的字节数
	closed    atomic.Bool
	done      chan struct{} // 置位 closed 的同时关闭：通知输出泵收尾
	// 关闭原因（仅在赢得 closed 置位的那次写入，输出泵在 done 之后读取）。code 为 0 = 不发 DETACH。
	dropCode   int
	dropReason string
	queryMatch int // output pump only
	queryUntil atomic.Pointer[time.Time]
}

// VT 字节、尺寸和模式应答共享一个队列，以网格应用顺序发送。
type viewerEvent struct {
	kind frameType
	data []byte
}

// closeWith 丢弃 viewer（积压超限）。它只置位并通知输出泵——DETACH 与关闭连接都由泵来做：
// 泵是这条连接在重建之后唯一的写者，可能正持着写锁阻塞在写上（最长 2s）；在这里等锁会把
// PTY 读循环卡住，Shell 的输出随之停摆。
func (v *viewer) closeWith(code int, reason string) {
	if !v.closed.CompareAndSwap(false, true) {
		return
	}
	v.dropCode, v.dropReason = code, reason
	if code != 0 {
		log.Printf("viewer 被丢弃（%s，积压 %d 字节）", reason, v.queued.Load())
	}
	close(v.done)
}

// sessionPaths 是 worker 需要的文件系统位置。histDir 不在启动时创建：
// 由录制写盘路径按需 MkdirAll，目录异常只降级录制（spec 011）。
type sessionPaths struct {
	histDir   string
	socketDir string
	dbPath    string
}

// session 是 worker 进程的全部状态：PTY、双网格、录制与 viewer 集合。
type session struct {
	id         string
	createdAt  time.Time
	lastActive atomic.Int64
	cli        bool

	cmd  *exec.Cmd
	ptmx *os.File

	grid       *libghostty.Terminal // 真实网格：吃全量原始字节（备用屏也进）
	shadow     *libghostty.Terminal // 影子网格：只吃主屏阶段字节，供全屏程序运行中重接还原主屏
	gridMu     sync.Mutex           // 同时保护 grid/shadow 的访问与 fedBytes 的更新
	gridFrozen bool                 // guarded by gridMu；置位后写网格的操作一律拒收（spec 011 退出采集切点）
	altf       altFilter
	scrollback int // guarded by gridMu

	curCols, curRows uint16     // 网格当前尺寸（跟随输入者）
	wideDims         viewerDims // guarded by gridMu

	rec           *recording
	queryQueue    chan []byte
	statusReplies chan []byte
	status        *workerStatus
	inputMu       sync.Mutex
	owner         *viewer // guarded by inputMu

	fedBytes atomic.Int64 // 已喂入真实网格的字节数（读循环在网格临界区内维护）

	viewersMu sync.Mutex
	viewers   map[*viewer]struct{} // 全部接入中的 viewer
	viewerWG  sync.WaitGroup
	ending    atomic.Bool
	end       exitMsg // published by closing each viewer queue

	done      chan struct{}
	closeOnce sync.Once
	stop      chan struct{}
}

// Test workers can synchronize around the real SQLite read in TestMain.
var workerScrollbackReader = readScrollback

// startWorkerSession prepares both grids and registers the launching viewer before
// starting the command. Only that viewer starts at byte zero without replay.
func startWorkerSession(paths sessionPaths, id string, config *workerConfig, first *viewer, reapOrphans bool,
	reportStartFailure func(error)) (_ *session, err error) {
	cwd, _ := os.UserHomeDir()
	argv := []string{defaultShell(), "-i"}
	env := append(os.Environ(), "TERM=xterm-256color")
	dims := viewerDims{Cols: gridCols, Rows: gridRows}
	cli := config != nil && config.WaitFirstViewer
	if config != nil {
		argv, cwd, dims = config.Argv, config.Cwd, config.Dims
		env = cliEnv()
		if !cli || os.Getenv("TERM") == "" {
			env = append(env, "TERM=xterm-256color")
		}
	}
	s := &session{
		id: id, createdAt: time.Now(), cli: cli,
		curCols: dims.Cols, curRows: dims.Rows, wideDims: dims, owner: first,
		queryQueue:    make(chan []byte, queryQueueSize),
		statusReplies: make(chan []byte, 16),
		status:        newWorkerStatus(),
		viewers:       make(map[*viewer]struct{}), done: make(chan struct{}),
		stop: make(chan struct{}),
	}
	s.lastActive.Store(s.createdAt.UnixMilli())
	if first != nil {
		s.viewers[first] = struct{}{}
		s.viewerWG.Add(1)
	}

	// 启动路径不再预创建任何历史文件（spec 011）：快照由录制协程按需落盘，
	// 启动失败的会话不会遗留空文件；失败原因仍经 reportStartFailure 回报握手。
	defer func() {
		if err == nil {
			return
		}
		if reportStartFailure != nil {
			reportStartFailure(err)
		}
	}()
	s.scrollback, err = workerScrollbackReader(paths.dbPath)
	if err != nil {
		log.Printf("读取 worker %s 的回滚设置失败，采用默认值: %v", id, err)
		s.scrollback, err = defaultScrollback, nil
	}
	options := []libghostty.TerminalOption{
		libghostty.WithSize(dims.Cols, dims.Rows),
		libghostty.WithMaxScrollbackBytes(math.MaxUint),
	}
	if s.scrollback != 0 {
		options = append(options, libghostty.WithMaxScrollbackLines(uint(s.scrollback)))
	}
	s.grid, err = libghostty.NewTerminal(append(options,
		libghostty.WithContinuationMaxBytes(1<<20),
		libghostty.WithWritePty(func(_ *libghostty.Terminal, data []byte) {
			s.onQueryReply(data)
		}),
		libghostty.WithProgramStatus(func(_ *libghostty.Terminal, report libghostty.ProgramStatus) {
			s.status.enqueue(statusEvent{report: report})
		}),
		libghostty.WithSemanticPrompt(func(_ *libghostty.Terminal, prompt libghostty.TerminalSemanticPrompt) {
			if prompt.Kind == libghostty.SemanticPromptStart {
				s.status.enqueue(statusEvent{prompt: true})
			}
		}),
	)...)
	if err != nil {
		return nil, err
	}
	s.shadow, err = libghostty.NewTerminal(options...)
	if err != nil {
		s.grid.Close()
		return nil, err
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = cwd, env
	var sigChld chan os.Signal
	if reapOrphans {
		sigChld = make(chan os.Signal, 1)
		signal.Notify(sigChld, syscall.SIGCHLD)
	}
	ptmx, err := startSessionPTY(cmd, dims)
	if err != nil {
		if sigChld != nil {
			signal.Stop(sigChld)
		}
		s.grid.Close()
		s.shadow.Close()
		return nil, fmt.Errorf("启动 %s 失败: %w", filepath.Base(argv[0]), err)
	}
	s.cmd, s.ptmx = cmd, ptmx
	command := filepath.Base(argv[0])
	if config != nil && config.webCommand != "" {
		command = config.webCommand
	}
	s.status.start(ptmx, cmd.Process.Pid, command, paths.socketDir, id, &s.lastActive)
	// 录制在 PTY 启动成功后才建立：检查点按稳态快照调度落盘，退出前由 finish
	// 调 close() 完成最终落盘。
	s.rec = newRecording(id, paths.histDir, defaultSnapshotSchedule, s.captureSnapshot)
	go s.writeQueryReplies()
	go s.run(sigChld)
	return s, nil
}

func (s *session) touchActivity() {
	now := time.Now().UnixMilli()
	for previous := s.lastActive.Load(); now > previous; previous = s.lastActive.Load() {
		if s.lastActive.CompareAndSwap(previous, now) {
			return
		}
	}
}

// syncScrollback serializes the disk check and update with CLI startup and live RPCs.
// A nil expected value is used only by CLI startup to adopt the current setting.
func (s *session) syncScrollback(path string, expected *int) error {
	s.gridMu.Lock()
	defer s.gridMu.Unlock()
	if s.ending.Load() || s.grid == nil || s.shadow == nil || s.gridFrozen {
		return errors.New("会话正在结束")
	}
	lines, err := workerScrollbackReader(path)
	if err != nil {
		return fmt.Errorf("读取回滚设置失败: %w", err)
	}
	if expected != nil && lines != *expected {
		return errors.New("配置已过期")
	}
	if lines == s.scrollback {
		return nil
	}
	unlimited := uint(math.MaxUint)
	var limit *uint
	if lines != 0 {
		value := uint(lines)
		limit = &value
	}
	for _, terminal := range []*libghostty.Terminal{s.grid, s.shadow} {
		if err := terminal.SetScrollbackMaxBytes(&unlimited); err != nil {
			return err
		}
		if err := terminal.SetScrollbackMaxLines(limit); err != nil {
			return err
		}
	}
	s.scrollback = lines
	if s.fedBytes.Load() > 0 {
		s.rec.markDirty()
	}
	return nil
}

func startSessionPTY(cmd *exec.Cmd, dims viewerDims) (*os.File, error) {
	master, slave, err := pty.Open()
	if err != nil {
		return nil, err
	}
	defer slave.Close()
	defer func() {
		if err != nil {
			_ = master.Close()
		}
	}()
	// creack/pty uses File.Fd during Open, which puts the master back in
	// blocking mode. Restore nonblocking I/O before starting the child.
	fd, err := master.SyscallConn()
	if err != nil {
		return nil, err
	}
	var setErr error
	if err = fd.Control(func(fd uintptr) { setErr = syscall.SetNonblock(int(fd), true) }); err != nil {
		return nil, err
	}
	if err = setErr; err != nil {
		return nil, err
	}
	if err = master.SetReadDeadline(time.Time{}); err != nil {
		return nil, err
	}
	if err = setSessionPTYSize(master, dims.Cols, dims.Rows); err != nil {
		return nil, err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if cmd.Env == nil {
		cmd.Env = cmd.Environ()
	}
	sshTTY := "SSH_TTY=" + slave.Name()
	env := cmd.Env[:0]
	for _, entry := range cmd.Env {
		if value, ok := strings.CutPrefix(entry, "SSH_TTY="); ok {
			if value != "" {
				sshTTY = entry
			}
		} else {
			env = append(env, entry)
		}
	}
	cmd.Env = append(env, sshTTY)
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	return master, nil
}

func setSessionPTYSize(file *os.File, cols, rows uint16) error {
	size := pty.Winsize{Cols: cols, Rows: rows}
	fd, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	err = fd.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&size)))
	})
	if errno != 0 {
		return errno
	}
	return err
}

func defaultShell() string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	return loginShell()
}

func loginShell() string {
	passwd, err := os.ReadFile("/etc/passwd")
	if err == nil {
		uid := strconv.Itoa(os.Getuid())
		for _, line := range strings.Split(string(passwd), "\n") {
			fields := strings.Split(line, ":")
			if len(fields) == 7 && fields[2] == uid && fields[6] != "" {
				return fields[6]
			}
		}
	}
	return "/bin/bash"
}

// 查询回调在 VTWrite 期间同步执行，不能等待 PTY 的写入或输入锁。
func (s *session) onQueryReply(data []byte) {
	if bytes.HasPrefix(data, []byte(oscStatusPrefix)) {
		reply := bytes.Clone(data)
		select {
		case s.statusReplies <- reply:
			return
		default:
		}
		select {
		case <-s.statusReplies:
		default:
		}
		s.statusReplies <- reply // one producer under gridMu, readers only free slots
		return
	}
	if s.hasLiveViewer() {
		return // 有 viewer 在看实时流：查询已随流转发，由浏览器应答
	}
	// 回调数据由 libghostty 提供，离开回调前拷贝。
	select {
	case s.queryQueue <- append([]byte(nil), data...):
	default:
	}
}

func (s *session) writeQueryReplies() {
	for {
		var reply []byte
		select {
		case reply = <-s.statusReplies:
		default:
			select {
			case reply = <-s.statusReplies:
			case reply = <-s.queryQueue:
			}
		}
		if reply == nil {
			return
		}
		s.inputMu.Lock()
		_, err := s.ptmx.Write(reply)
		s.inputMu.Unlock()
		if err != nil {
			return
		}
	}
}

// hasLiveViewer 是否存在已拿到实时流切点的 viewer。
func (s *session) hasLiveViewer() bool {
	s.viewersMu.Lock()
	defer s.viewersMu.Unlock()
	fed := s.fedBytes.Load()
	for v := range s.viewers {
		if !v.closed.Load() && v.cutOffset.Load() <= fed {
			return true
		}
	}
	return false
}

// readLoop：PTY 的持续读取是会话独立运行的前提，任何外部通道都不得阻塞它。
func (s *session) readLoop() {
	buf := make([]byte, 64<<10)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			s.handleOutput(append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			break
		}
	}
}

// handleOutput：喂双网格 → 脏标记 → 广播给所有 viewer（各自有界队列，满则仅丢弃该 viewer）。
func (s *session) handleOutput(batch []byte) {
	// 真实网格吃全量；影子网格只吃主屏段（过滤器切分）。
	// fedBytes 必须在临界区内更新：重建的切点取自它，若在解锁后写，
	// 重建可能读到旧值——刚喂入的字节「在重建画面里 + 又被实时流重发」
	// （验收 15 实测抓到过：5 行重复）。
	s.gridMu.Lock()
	defer s.gridMu.Unlock()
	if len(batch) == 0 || s.grid == nil || s.gridFrozen {
		return
	}
	s.touchActivity()
	if s.status != nil {
		s.status.noteActivity()
	}
	start := s.fedBytes.Load()
	feedGround(s.grid, batch)
	for _, sg := range s.altf.process(batch) {
		if !sg.shadow {
			continue
		}
		feedGround(s.shadow, sg.data)
	}
	s.fedBytes.Store(start + int64(len(batch)))
	s.rec.markDirty()

	// 广播：只送各 viewer 切点之后的字节（切点之前的已在各自重建画面里）。
	// 积压按字节计（queueBytes），槽数只是碎块突发的余量：PTY 的一批可能只有几十字节
	// （Shell 回显长行时逐段重绘），按块计会把几 KB 的积压误判成慢消费者。
	s.viewersMu.Lock()
	defer s.viewersMu.Unlock()
	if s.end.Reason != "" {
		return
	}
	for v := range s.viewers {
		if v.closed.Load() {
			continue
		}
		cut := v.cutOffset.Load()
		var tail []byte
		switch {
		case start >= cut:
			tail = batch
		case start+int64(len(batch)) > cut:
			tail = batch[cut-start:]
		default:
			tail = nil
		}
		if len(tail) == 0 {
			continue
		}
		if v.queued.Add(int64(len(tail))) > queueBytes {
			v.closeWith(4001, "too slow")
			continue
		}
		select {
		case v.queue <- viewerEvent{kind: ftOutput, data: tail}:
		default:
			v.closeWith(4001, "too slow")
		}
	}
}

// resize 串行应用 PTY 和双网格尺寸。调用方持 inputMu 时，晋升与对应输入不会被其他 viewer 打断。
func (s *session) resize(cols, rows uint16) {
	s.gridMu.Lock()
	defer s.gridMu.Unlock()
	s.resizeLocked(cols, rows)
}

func (s *session) resizeLocked(cols, rows uint16) {
	if s.ending.Load() || s.grid == nil || s.gridFrozen || (s.curCols == cols && s.curRows == rows) {
		return
	}
	if err := setSessionPTYSize(s.ptmx, cols, rows); err != nil {
		log.Printf("设置 PTY 尺寸失败: %v", err)
		return
	}
	_ = s.grid.Resize(cols, rows, 0, 0)
	_ = s.shadow.Resize(cols, rows, 0, 0)
	s.curCols, s.curRows = cols, rows
	if cols >= gridCols || cols >= s.wideDims.Cols {
		s.wideDims = viewerDims{Cols: cols, Rows: rows}
	}
	if s.fedBytes.Load() > 0 {
		s.rec.markDirty()
	}
	// 播放切点与 VT 入队同受 gridMu 保护，保证前后两侧的字节不会越过尺寸事件。
	s.viewersMu.Lock()
	defer s.viewersMu.Unlock()
	if s.end.Reason != "" {
		return
	}
	cut := s.fedBytes.Load()
	event := viewerEvent{kind: ftSize, data: mustJSON(sizeMsg{Cols: cols, Rows: rows})}
	for v := range s.viewers {
		if v.closed.Load() || v.cutOffset.Load() > cut {
			continue
		}
		select {
		case v.queue <- event:
		default:
			v.closeWith(4001, "too slow")
		}
	}
}

// changeFullWidth holds gridMu through both the resize and the response so
// neither output nor another resize can overtake the mode transition.
// The caller holds inputMu, which guards viewer declarations and ownership.
func (s *session) changeFullWidth(v *viewer, msg resizeMsg) {
	s.gridMu.Lock()
	defer s.gridMu.Unlock()
	if s.ending.Load() || v.closed.Load() {
		return
	}

	var widest viewerDims
	s.viewersMu.Lock()
	for peer := range s.viewers {
		dims := peer.dims
		if peer == v || peer.closed.Load() || peer.locked || !dims.valid() {
			continue
		}
		if dims.Cols > widest.Cols || (dims.Cols == widest.Cols && dims.Rows > widest.Rows) {
			widest = dims
		}
	}
	s.viewersMu.Unlock()

	status := widthEnabled
	if msg.ExpandOnly {
		if msg.Cols >= max(s.curCols, widest.Cols) {
			v.locked = false
			v.dims = viewerDims{msg.Cols, msg.Rows}
			if msg.Cols > s.curCols {
				s.resizeLocked(msg.Cols, msg.Rows)
			}
			status = widthExited
		}
	} else {
		target := viewerDims{s.curCols, s.curRows}
		if widest.Cols >= gridCols {
			if widest.Cols > target.Cols {
				target = widest
			}
		} else {
			hist := s.wideDims
			if hist.valid() && hist.Cols >= gridCols {
				hist.Cols = min(hist.Cols, fullWidthMaxCols)
				if hist.Cols > target.Cols {
					target = hist
				}
			} else if widest.Cols > target.Cols {
				target = widest
			}
			if widest.Cols == 0 && fullWidthMinCols > target.Cols {
				target = viewerDims{fullWidthMinCols, min(200, max(s.curRows, msg.FitRows))}
			}
		}
		if target.Cols > max(msg.FitCols, s.curCols) {
			s.resizeLocked(target.Cols, target.Rows)
		}
		if s.curCols > msg.FitCols {
			v.locked = true
			v.dims = viewerDims{}
			if s.owner == v {
				s.owner = nil
			}
		} else {
			status = widthWidest
		}
	}

	s.viewersMu.Lock()
	defer s.viewersMu.Unlock()
	if s.end.Reason != "" || s.ending.Load() || v.closed.Load() {
		return
	}
	select {
	case v.queue <- viewerEvent{kind: ftFullWidth, data: mustJSON(fullWidthMsg{Status: status})}:
	default:
		v.closeWith(4001, "too slow")
	}
}

// restoreWidth holds gridMu from candidate selection through resize so a restore
// never shrinks the grid. The caller holds inputMu, which guards viewer dimensions.
func (s *session) restoreWidth() {
	s.gridMu.Lock()
	defer s.gridMu.Unlock()

	var target viewerDims
	s.viewersMu.Lock()
	for v := range s.viewers {
		dims := v.dims
		if v.closed.Load() || v.locked || !dims.valid() || dims.Cols <= s.curCols {
			continue
		}
		if dims.Cols > target.Cols || (dims.Cols == target.Cols && dims.Rows > target.Rows) {
			target = dims
		}
	}
	s.viewersMu.Unlock()
	if target.Cols < gridCols && s.wideDims.valid() && s.wideDims.Cols > s.curCols {
		target = s.wideDims
	}
	if target.Cols > s.curCols {
		s.resizeLocked(target.Cols, target.Rows)
	}
}

// currentDims 返回网格当前尺寸；会话结束后返回零值。
func (s *session) currentDims() (uint16, uint16) {
	s.gridMu.Lock()
	defer s.gridMu.Unlock()
	if s.grid == nil {
		return 0, 0
	}
	return s.curCols, s.curRows
}

// rebuildFor 在当前切点为指定 viewer 生成重建画面（U0 定案）。备用屏激活时用
// 影子网格还原主屏，再进入备用屏还原活动屏。切点、画面与尺寸锁内对齐。
func (s *session) rebuildFor(v *viewer) ([]byte, []byte, uint16, uint16, error) {
	s.gridMu.Lock()
	defer s.gridMu.Unlock()
	if s.grid == nil {
		return nil, nil, 0, 0, errors.New("会话已结束")
	}

	v.cutOffset.Store(s.fedBytes.Load())

	screen, err := s.grid.ActiveScreen()
	if err != nil {
		return nil, nil, 0, 0, err
	}
	var out []byte
	if screen == libghostty.ScreenAlternate {
		mode := libghostty.ModeBracketedPaste
		realPaste, err := s.grid.Mode(mode)
		if err != nil {
			return nil, nil, 0, 0, err
		}
		shadowPaste, err := s.shadow.Mode(mode)
		if err != nil {
			return nil, nil, 0, 0, err
		}
		if shadowPaste {
			if err := s.shadow.SetMode(mode, false); err != nil {
				return nil, nil, 0, 0, err
			}
		}
		sh, err := formatVT(s.shadow)
		if shadowPaste {
			err = errors.Join(err, s.shadow.SetMode(mode, true))
		}
		if err != nil {
			return nil, nil, 0, 0, err
		}
		rt, err := formatVT(s.grid)
		if err != nil {
			return nil, nil, 0, 0, err
		}
		if realPaste {
			out = make([]byte, 0, len("\x1b[?2004h")+len(sh)+len("\x1b[?1049h")+len(rt))
			out = append(out, "\x1b[?2004h"...)
			out = append(out, sh...)
		} else {
			out = sh
		}
		out = append(append(out, "\x1b[?1049h"...), rt...)
	} else {
		out, err = formatVT(s.grid)
		if err != nil {
			return nil, nil, 0, 0, err
		}
	}

	var cont []byte
	if g, err := s.grid.VTGround(); err == nil && !g {
		// 切点落在序列中间：把未完成序列的字节作为实时流前缀补发
		//（U0-8a 验证过，浏览器端与 worker 端状态一致）。
		cont, _ = s.grid.Continuation()
	}
	return out, cont, s.curCols, s.curRows, nil
}

// attached 是否存在接入中的 viewer（已被丢弃、尚未摘除的不算）。
func (s *session) attached() bool {
	s.viewersMu.Lock()
	defer s.viewersMu.Unlock()
	for v := range s.viewers {
		if !v.closed.Load() {
			return true
		}
	}
	return false
}

func (s *session) shutdown() {
	s.closeOnce.Do(func() { close(s.stop) })
	<-s.done
}

func exitCode(status syscall.WaitStatus) *int {
	switch {
	case status.Exited():
		code := status.ExitStatus()
		return &code
	case status.Signaled():
		code := 128 + int(status.Signal())
		return &code
	}
	return nil
}

func (s *session) run(sigChld chan os.Signal) {
	mainDone := make(chan *int, 1)
	base := s.cmd.Process.Pid
	var procMu sync.Mutex
	mainExited := false
	go func() {
		if sigChld == nil {
			err := s.cmd.Wait()
			if state := s.cmd.ProcessState; state != nil {
				mainDone <- exitCode(state.Sys().(syscall.WaitStatus))
			} else {
				log.Printf("等待目标进程失败: %v", err)
				mainDone <- nil
			}
			return
		}
		defer signal.Stop(sigChld)
		for {
			var status syscall.WaitStatus
			procMu.Lock()
			pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
			if pid == base || err == syscall.ECHILD {
				mainExited = true
			}
			procMu.Unlock()

			switch {
			case err == syscall.EINTR:
				continue
			case err != nil:
				log.Printf("等待目标进程失败: %v", err)
				mainDone <- nil
				return
			case pid == base:
				mainDone <- exitCode(status)
				return
			case pid == 0:
				<-sigChld
			}
		}
	}()
	signalMain := func(sig syscall.Signal) {
		procMu.Lock()
		defer procMu.Unlock()
		if !mainExited {
			_ = s.cmd.Process.Signal(sig)
		}
	}

	outputDone := make(chan struct{})
	go func() {
		s.readLoop()
		close(outputDone)
	}()

	reason := "shell-exit"
	if s.cli {
		reason = "command-exit"
	}
	var code *int
	select {
	case code = <-mainDone:
		if code == nil {
			reason = "worker-error"
		}
	case <-s.stop:
		reason = "killed"
		signalMain(syscall.SIGHUP)
		signalDescendants(base, syscall.SIGTERM)
		select {
		case code = <-mainDone:
		case <-time.After(killGrace):
			signalMain(syscall.SIGKILL)
			code = <-mainDone
		}
	}
	if sigChld != nil {
		_ = s.cmd.Process.Release()
	}
	s.ending.Store(true)

	// The main child has already been waited for. Any remaining children
	// are adopted descendants, including jobs that still hold the slave PTY.
	select {
	case <-outputDone:
	case <-time.After(100 * time.Millisecond):
	}
	reapTree(base)
	_ = s.ptmx.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	<-outputDone
	_ = s.ptmx.Close()
	// Wait for a successful in-flight input write to record its activity before ended.
	s.inputMu.Lock()
	s.inputMu.Unlock()
	s.finish(exitMsg{Reason: reason, ExitCode: code})
}

func (s *session) finish(end exitMsg) {
	s.ending.Store(true)
	if s.status != nil {
		s.status.finish()
	}

	s.viewersMu.Lock()
	s.end = end
	for v := range s.viewers {
		close(v.queue)
	}
	s.viewersMu.Unlock()

	flushed := make(chan struct{})
	go func() {
		s.viewerWG.Wait()
		close(flushed)
	}()
	select {
	case <-flushed:
	case <-time.After(frameBudget + exitWriteBudget):
		s.viewersMu.Lock()
		for v := range s.viewers {
			_ = v.conn.close()
		}
		s.viewersMu.Unlock()
		<-flushed
	}

	// 建立明确的最终采集切点：此后 handleOutput / resize / syncScrollback 一律
	// 拒收（快照采集 captureSnapshot 不受影响）。先释放锁再等最终落盘，
	// 采集回调需要短暂进入 gridMu，绝不能在持锁状态下等待。
	s.gridMu.Lock()
	s.gridFrozen = true
	s.gridMu.Unlock()

	// 在销毁网格之前等录制协程完成退出前的最终落盘（收到 stop 即做最后一次
	// 同步采集与写盘），保证关闭窗口前的所有输出都进入归档。
	s.rec.close()

	s.gridMu.Lock()
	s.grid.Close()
	s.shadow.Close()
	s.grid, s.shadow = nil, nil
	close(s.queryQueue)
	if s.statusReplies != nil {
		close(s.statusReplies)
	}
	s.gridMu.Unlock()
	close(s.done)
}

// captureSnapshot 在 gridMu 临界区内导出归档快照载荷并立即取走字节切片（压缩与
// 写盘由录制协程在锁外完成）。expectedGen 是调度循环锁外看到的脏代数：周期防抖
// 到期（非 final）时若锁外读之后、拿锁之前又有新输出（dirtyGen > expectedGen），
// 跳过本次格式化并返回最新代数，由调度循环顺延防抖；final（maxInterval 到期或
// 退出最终落盘）直接采集最新状态。不受 gridFrozen 拦截——退出切点后的最终采集
// 依赖它。
func (s *session) captureSnapshot(expectedGen uint64, final bool) captureResult {
	s.gridMu.Lock()
	defer s.gridMu.Unlock()
	if s.grid == nil {
		return captureResult{gen: s.rec.dirtyGen.Load()}
	}
	if s.fedBytes.Load() == 0 {
		// 全程零输出的会话不产生任何历史文件。
		return captureResult{gen: s.rec.dirtyGen.Load()}
	}
	cur := s.rec.dirtyGen.Load()
	if !final && cur > expectedGen {
		return captureResult{gen: cur, skipped: true}
	}
	vt, err := formatArchiveVT(s.grid, s.shadow)
	if err != nil {
		return captureResult{gen: cur, err: err}
	}
	plain, err := formatArchivePlain(s.grid, s.shadow)
	if err != nil {
		return captureResult{gen: cur, err: err}
	}
	return captureResult{vt: vt, plain: plain, gen: cur}
}

func (s *session) removeViewer(v *viewer) {
	s.viewersMu.Lock()
	delete(s.viewers, v)
	s.viewersMu.Unlock()
	// The reader clears the owner after its last input. The output pump
	// never waits on the PTY input lock when dropping a viewer.
}

// ---- 进程树回收 ----

// setSubreaper 把 worker 设为子进程收割者：孤儿化的后代（后台作业在 Shell 死后
// 被 reparent）改收养到 worker，关闭时按树回收，而不是泄漏给 init。
func setSubreaper() error {
	// prctl(PR_SET_CHILD_SUBREAPER = 36, 1)
	_, _, errno := syscall.Syscall(syscall.SYS_PRCTL, 36, 1, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

const (
	reapPoll      = 50 * time.Millisecond
	reapAfterKill = 500 * time.Millisecond
)

// Shell 退出时，过继的作业归 worker。进程组是快速路径，worker 后代才是回收范围。
func signalDescendants(base int, sig syscall.Signal) {
	tree := descendants(os.Getpid())
	for _, pid := range tree {
		if group, err := syscall.Getpgid(pid); err == nil && group == base {
			_ = syscall.Kill(-base, sig)
			break
		}
	}
	for _, pid := range tree {
		_ = syscall.Kill(pid, sig)
	}
}

// reapTree is called after the main waiter returns.
func reapTree(base int) {
	wait := func(deadline time.Time, killing bool) bool {
		for time.Now().Before(deadline) {
			pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil)
			switch {
			case errors.Is(err, syscall.ECHILD):
				return true
			case errors.Is(err, syscall.EINTR), pid > 0:
				continue
			case err != nil:
				log.Printf("回收会话子进程失败: %v", err)
			case killing:
				// 继续覆盖等待期间过继到 worker 的后代。
				signalDescendants(base, syscall.SIGKILL)
			}
			time.Sleep(reapPoll)
		}
		return false
	}

	signalDescendants(base, syscall.SIGTERM)
	if wait(time.Now().Add(killGrace), false) {
		return
	}
	signalDescendants(base, syscall.SIGKILL)
	if !wait(time.Now().Add(reapAfterKill), true) {
		log.Printf("会话子进程未能在 SIGKILL 后 %v 内全部回收", reapAfterKill)
	}
}

// descendants 返回 base 的全部存活后代 pid（经 /proc 一次扫描 + BFS）。
func descendants(base int) []int {
	type proc struct {
		pid  int
		ppid int
	}
	var procs []proc
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid := 0
		for _, c := range e.Name() {
			if c < '0' || c > '9' {
				pid = 0
				break
			}
			pid = pid*10 + int(c-'0')
		}
		if pid == 0 {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// stat: pid (comm) state ppid ...——comm 可含空格与括号，从最后一个 ')' 后取字段
		idx := strings.LastIndexByte(string(b), ')')
		if idx < 0 {
			continue
		}
		fields := strings.Fields(string(b[idx+1:]))
		if len(fields) < 2 {
			continue
		}
		ppid := 0
		for _, c := range fields[1] {
			if c < '0' || c > '9' {
				ppid = 0
				break
			}
			ppid = ppid*10 + int(c-'0')
		}
		procs = append(procs, proc{pid: pid, ppid: ppid})
	}
	children := map[int][]int{}
	for _, p := range procs {
		children[p.ppid] = append(children[p.ppid], p.pid)
	}
	var out []int
	stack := []int{base}
	seen := map[int]bool{base: true}
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range children[p] {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
				stack = append(stack, c)
			}
		}
	}
	return out
}

// ---- 喂法与格式化 ----

// feedGround 把一批字节喂入一台网格：ground 时整批直写（快路径）；停在序列中间
// 时用 VTWriteUntil 喂到回到 ground 为止（U0-8a 定案；已在 ground 时它消耗 0 字节，
// 不能用它推进普通文本）。
func feedGround(t *libghostty.Terminal, batch []byte) {
	rest := batch
	for len(rest) > 0 {
		if g, err := t.VTGround(); err == nil && g {
			t.VTWrite(rest)
			return
		}
		stop, err := t.VTWriteUntil(rest, libghostty.TerminalBoundaryGround)
		if err != nil {
			return
		}
		if stop.Consumed == 0 {
			t.VTWrite(rest)
			return
		}
		rest = rest[stop.Consumed:]
	}
}

// formatVTExtras 把一台网格的当前屏（含其滚动历史）按指定 extras 序列化为 VT，
// 经 Formatter.WriteTo 写进 Go 内存缓冲（规避 Format() 的 C 侧整份分配与
// C.int 长度上限）。
func formatVTExtras(t *libghostty.Terminal, extras libghostty.FormatterExtras) ([]byte, error) {
	f, err := libghostty.NewFormatter(t,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatVT),
		libghostty.WithFormatterExtras(extras),
	)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var buf bytes.Buffer
	if _, err := f.WriteTo(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// formatVT 用全量 extras 序列化为 VT。调色板除外：extras 里的 OSC 4 会把
// libghostty 内置深色调色板下发进浏览器，覆盖前端深/浅色主题配好的 ANSI 16 色；
// 老 worker 的快照仍带 OSC 4，由前端 parser 拦截兜底（见 TerminalView.vue）。
func formatVT(t *libghostty.Terminal) ([]byte, error) {
	return formatVTExtras(t, libghostty.FormatterExtrasAll&^libghostty.FormatterExtraPalette)
}

// formatPlain 输出无转义序列的 UTF-8 纯文本：裁去行尾空白、还原软折行为完整
// 逻辑行，供 zgrep 直接检索与阅读。
func formatPlain(t *libghostty.Terminal) ([]byte, error) {
	f, err := libghostty.NewFormatter(t,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
		libghostty.WithFormatterTrim(true),
		libghostty.WithFormatterUnwrap(true),
	)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var buf bytes.Buffer
	if _, err := f.WriteTo(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// formatArchiveVT 导出归档 VT 快照（spec 011 §1.2）。备用屏激活时先以无 extras 的
// 主屏段（影子网格）归档主屏文本与每格样式——从源头避免主屏的 DECSTBM 滚动区、
// 终端模式、超链接或字符集越过切屏点泄漏到备用屏——再以 \x1b[0m 清掉末尾单元格
// SGR 属性并显式切入备用屏，最后用完整 formatVT 还原备用屏。
func formatArchiveVT(grid, shadow *libghostty.Terminal) ([]byte, error) {
	screen, err := grid.ActiveScreen()
	if err != nil {
		return nil, err
	}
	if screen != libghostty.ScreenAlternate {
		return formatVT(grid)
	}
	main, err := formatVTExtras(shadow, libghostty.FormatterExtrasNone)
	if err != nil {
		return nil, err
	}
	alt, err := formatVT(grid)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(main)+len(alt)+len("\x1b[0m\x1b[?1049h"))
	out = append(out, main...)
	out = append(out, "\x1b[0m\x1b[?1049h"...)
	return append(out, alt...), nil
}

// formatArchivePlain 导出归档纯文本（spec 011 §1.2）。备用屏激活时合并主屏与
// 备用屏文本：一方为空直接取另一方；双方均非空且首尾都无换行时才补单个换行，
// 既保证内容分界清晰，又不额外制造重复空行。
func formatArchivePlain(grid, shadow *libghostty.Terminal) ([]byte, error) {
	screen, err := grid.ActiveScreen()
	if err != nil {
		return nil, err
	}
	if screen != libghostty.ScreenAlternate {
		return formatPlain(grid)
	}
	sh, err := formatPlain(shadow)
	if err != nil {
		return nil, err
	}
	rt, err := formatPlain(grid)
	if err != nil {
		return nil, err
	}
	if len(sh) == 0 {
		return rt, nil
	}
	if len(rt) == 0 {
		return sh, nil
	}
	if !bytes.HasSuffix(sh, []byte("\n")) && !bytes.HasPrefix(rt, []byte("\n")) {
		sh = append(sh, '\n')
	}
	return append(sh, rt...), nil
}

// mustJSON 序列化协议载荷；失败视为编程错误（panic 合理）。
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
