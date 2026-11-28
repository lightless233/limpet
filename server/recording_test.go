package main

// Spec 011 §5.1 的录制与快照行为单测：双格式落盘、60fps 重绘去重、备用屏状态隔离、
// 检查点调度（settleDelay / minInterval / maxInterval）、失败隔离与退出必落盘。

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mitchellh.com/libghostty"
)

// newSnapshotGrid 建一台测试网格。
func newSnapshotGrid(t *testing.T, cols, rows uint16) *libghostty.Terminal {
	t.Helper()
	grid, err := libghostty.NewTerminal(libghostty.WithSize(cols, rows))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(grid.Close)
	return grid
}

// newSnapshotSession 构造带真实快照录制的手工 session（不启动 PTY），返回会话与历史目录。
func newSnapshotSession(t *testing.T, cols, rows uint16, sched snapshotSchedule) (*session, string) {
	t.Helper()
	dir := t.TempDir()
	s := &session{
		id: newID(), grid: newSnapshotGrid(t, cols, rows), shadow: newSnapshotGrid(t, cols, rows),
		curCols: cols, curRows: rows,
		queryQueue: make(chan []byte, queryQueueSize),
		viewers:    make(map[*viewer]struct{}),
		done:       make(chan struct{}),
		stop:       make(chan struct{}),
	}
	s.rec = newRecording(s.id, dir, sched, s.captureSnapshot)
	t.Cleanup(func() {
		s.rec.close() // 必须先于网格销毁完成最终落盘
		s.grid.Close()
		s.shadow.Close()
	})
	return s, dir
}

// readArchive 冷读取并解压指定归档快照（同时校验其为合法 gzip）。
func readArchive(t *testing.T, dir, id, ext string) []byte {
	t.Helper()
	path := filepath.Join(dir, id+ext)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", path, err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("%s 不是合法 gzip: %v", path, err)
	}
	out, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("解压 %s 失败: %v", path, err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("关闭 %s 失败: %v", path, err)
	}
	return out
}

// waitFlushedGen 等待录制器推进到至少 want 代数。
func waitFlushedGen(r *recording, want uint64, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if r.flushedGen.Load() >= want {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return r.flushedGen.Load() >= want
}

// waitFile 等待指定文件出现。
func waitFile(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// fakeCapture 以当前脏代数命名载荷的假采集回调；content 注入可区分的动态内容。
type fakeCapture struct {
	r       *recording
	calls   atomic.Int64
	content atomic.Value // string
}

func newFakeCapture(dir, id string, sched snapshotSchedule) *fakeCapture {
	f := &fakeCapture{}
	f.content.Store("initial-state")
	var r *recording
	capture := func(expectedGen uint64, final bool) captureResult {
		f.calls.Add(1)
		gen := r.dirtyGen.Load()
		text := f.content.Load().(string)
		return captureResult{
			vt:    []byte("vt|" + text + "|gen-" + strconv.FormatUint(gen, 10)),
			plain: []byte("txt|" + text + "|gen-" + strconv.FormatUint(gen, 10)),
			gen:   gen,
		}
	}
	r = newRecording(id, dir, sched, capture)
	f.r = r
	return f
}

// spec 011 §5.1-1：双格式输出、压缩与权限；不再生成 .log / .meta。
func TestSnapshotDualFormatAndPermissions(t *testing.T) {
	s, dir := newSnapshotSession(t, gridCols, gridRows, defaultSnapshotSchedule)
	s.handleOutput([]byte("\x1b[32mgreen-line\r\n"))
	s.handleOutput([]byte(strings.Repeat("L", 120) + "\x1b[0m tail")) // 超过列宽：软折行
	s.rec.close()

	for _, ext := range []string{".log", ".meta"} {
		if _, err := os.Stat(filepath.Join(dir, s.id+ext)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("遗留旧格式文件 %s: %v", ext, err)
		}
	}
	for _, ext := range []string{".vt.gz", ".txt.gz"} {
		info, err := os.Stat(filepath.Join(dir, s.id+ext))
		if err != nil {
			t.Fatalf("缺少归档 %s%s: %v", s.id, ext, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s%s 权限 = %o, want 600", s.id, ext, perm)
		}
	}

	vt := readArchive(t, dir, s.id, ".vt.gz")
	if strings.Contains(string(vt), "\x1b]4;") {
		t.Error("VT 快照含 OSC 4 调色板")
	}
	if !regexp.MustCompile(`\x1b\[[0-9;]*m`).Match(vt) {
		t.Error("VT 快照丢失 SGR 样式序列")
	}
	if !bytes.Contains(vt, []byte("green-line")) {
		t.Error("VT 快照丢失正文")
	}

	txt := string(readArchive(t, dir, s.id, ".txt.gz"))
	if strings.ContainsRune(txt, '\x1b') {
		t.Errorf("纯文本快照含转义序列: %q", txt)
	}
	if !strings.Contains(txt, strings.Repeat("L", 120)) {
		t.Error("纯文本快照未还原软折行为单行")
	}
	if strings.Contains(txt, " \n") {
		t.Errorf("纯文本快照行尾空白未裁剪: %q", txt)
	}
	if !strings.Contains(txt, "tail") {
		t.Error("纯文本快照丢失正文")
	}
}

// spec 011 §5.1-2：60fps TUI 重绘去重——数 MiB 原始突发只落稳态快照，两份
// .gz 总大小收敛到 32 KiB 以内。
func TestSnapshotDedupesHighFrequencyRedraw(t *testing.T) {
	s, dir := newSnapshotSession(t, gridCols, gridRows, defaultSnapshotSchedule)
	frame := func(i int) []byte {
		var b bytes.Buffer
		b.WriteString("\x1b[?2026h\x1b[2J\x1b[H")
		for row := 0; row < 20; row++ {
			fmt.Fprintf(&b, "ANIM row-%02d frame-%d\r\n", row, i)
		}
		b.WriteString("\x1b[?2026l")
		return b.Bytes()
	}
	for i := 0; i < 5000; i++ {
		s.handleOutput(frame(i))
	}
	s.handleOutput([]byte("FINAL-STATE"))
	raw := s.fedBytes.Load()
	if raw < 1<<20 {
		t.Fatalf("原始突发流量仅 %d 字节，测试失去分辨力", raw)
	}
	s.rec.close()

	vt := readArchive(t, dir, s.id, ".vt.gz")
	txt := string(readArchive(t, dir, s.id, ".txt.gz"))
	if !strings.Contains(txt, "FINAL-STATE") || !bytes.Contains(vt, []byte("FINAL-STATE")) {
		t.Error("快照丢失最终稳态内容")
	}
	if !strings.Contains(txt, "frame-4999") {
		t.Error("快照丢失最后一帧动画内容")
	}
	if strings.Contains(txt, "frame-0\n") {
		t.Error("快照残留了早期动画帧")
	}
	// 最后一帧占满 20 行：稳态文本里只应出现它的 20 处帧标记。
	if n := strings.Count(txt, "frame-"); n != 20 {
		t.Errorf("稳态文本含 %d 处动画帧标记，未去重", n)
	}
	total := int64(0)
	for _, ext := range []string{".vt.gz", ".txt.gz"} {
		info, err := os.Stat(filepath.Join(dir, s.id+ext))
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	t.Logf("60fps 突发：原始 %d 字节 → .vt.gz + .txt.gz 共 %d 字节", raw, total)
	if total >= 32<<10 {
		t.Errorf("两份快照共 %d 字节，未收敛到 32 KiB 以内（原始 %d 字节）", total, raw)
	}
}

// spec 011 §5.1-3（SGR 颜色隔离）：主屏以非默认颜色结尾、备用屏 \x1b[0m 后写默认
// 样式文本，未退出备用屏触发快照：同尺寸重放后备用屏不继承主屏结尾颜色，
// 退出备用屏后主屏历史与单元格颜色完整还原；纯文本快照衔接处无多余空行。
func TestSnapshotAltScreenColorIsolation(t *testing.T) {
	s, dir := newSnapshotSession(t, gridCols, gridRows, defaultSnapshotSchedule)
	s.handleOutput([]byte("\x1b[31mMAIN-A\r\nMAIN-B\x1b[36m"))   // 主屏历史以青色结尾
	s.handleOutput([]byte("\x1b[?1049h\x1b[0m\x1b[HALT-SCREEN")) // 切入备用屏、清样式并回到行首
	s.rec.close()

	vt := readArchive(t, dir, s.id, ".vt.gz")
	idx := bytes.LastIndex(vt, []byte("\x1b[?1049h"))
	if idx < 0 {
		t.Fatalf("备用屏激活时归档缺少切屏标记: %q", vt)
	}
	main, alt := vt[:idx], vt[idx:]
	// libghostty 把 SGR 31/36 规范化为 38;5;1 / 38;5;6（索引色）。
	if !bytes.Contains(main, []byte("MAIN-A")) || !bytes.Contains(main, []byte("\x1b[38;5;1m")) {
		t.Errorf("主屏归档段丢失带颜色历史: %q", main)
	}
	if !bytes.Contains(alt, []byte("ALT-SCREEN")) {
		t.Errorf("备用屏归档段丢失内容: %q", alt)
	}

	fresh := newSnapshotGrid(t, gridCols, gridRows)
	feedGround(fresh, vt)
	// ALT 不继承主屏结尾颜色：重放后备用屏的光标写入样式应回到默认。
	replayedVT, err := formatVT(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(replayedVT, []byte("\x1b[38;5;6m")) {
		t.Errorf("备用屏继承了主屏结尾颜色: %q", replayedVT)
	}
	if !bytes.Contains(replayedVT, []byte("ALT-SCREEN")) {
		t.Errorf("重放后备用屏内容丢失: %q", replayedVT)
	}
	feedGround(fresh, []byte("\x1b[?1049l"))
	mainText, err := formatPlain(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mainText), "MAIN-A") || !strings.Contains(string(mainText), "MAIN-B") {
		t.Errorf("退出备用屏后主屏历史丢失: %q", mainText)
	}
	mainVT, err := formatVT(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(mainVT, []byte("\x1b[38;5;1m")) {
		t.Error("退出备用屏后主屏单元格颜色丢失")
	}

	txt := string(readArchive(t, dir, s.id, ".txt.gz"))
	for _, want := range []string{"MAIN-A", "MAIN-B", "ALT-SCREEN"} {
		if !strings.Contains(txt, want) {
			t.Errorf("纯文本快照缺少 %s: %q", want, txt)
		}
	}
	if !strings.Contains(txt, "MAIN-B\nALT-SCREEN") || strings.Contains(txt, "\n\n") {
		t.Errorf("主屏与备用屏衔接处换行处理不当: %q", txt)
	}
}

// spec 011 §5.1-3（滚动区隔离）：12×5 终端主屏设 2..4 窄滚动区后切入备用屏重置
// 全屏滚动区写满 5 行，运行期周期检查点触发快照：重放后备用屏 5 行完整保留，
// 退出备用屏后主屏历史仍在；再次快照恢复纯主屏输出且无备用屏残留。
func TestSnapshotAltScreenScrollRegionIsolation(t *testing.T) {
	sched := snapshotSchedule{settleDelay: 120 * time.Millisecond, minInterval: 10 * time.Millisecond, maxInterval: 5 * time.Second}
	s, dir := newSnapshotSession(t, 12, 5, sched)

	s.handleOutput([]byte("\x1b[31mMAIN-TOP\r\nSECOND-LINE\r\n"))
	s.handleOutput([]byte("\x1b[2;4r"))                                     // 主屏窄滚动区
	s.handleOutput([]byte("\x1b[?1049h\x1b[0m\x1b[r1\r\n2\r\n3\r\n4\r\n5")) // 备用屏重置滚动区并写满 5 行

	if !waitFlushedGen(s.rec, 1, 3*time.Second) {
		t.Fatal("运行期周期检查点未首次落盘")
	}
	vt := readArchive(t, dir, s.id, ".vt.gz")
	idx := bytes.LastIndex(vt, []byte("\x1b[?1049h"))
	if idx < 0 {
		t.Fatalf("备用屏激活时归档缺少切屏标记: %q", vt)
	}
	if main := vt[:idx]; !bytes.Contains(main, []byte("MAIN-TOP")) {
		t.Errorf("主屏归档段丢失历史: %q", main)
	}

	// 同尺寸重放：备用屏 5 行完整保留（不得因继承主屏 2..4 滚动区而丢行）。
	fresh := newSnapshotGrid(t, 12, 5)
	feedGround(fresh, vt)
	altText, err := formatPlain(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(altText), "1\n2\n3\n4\n5") {
		t.Errorf("重放后的备用屏内容不完整: %q", altText)
	}
	// 退出备用屏：主屏历史内容仍在。
	feedGround(fresh, []byte("\x1b[?1049l"))
	mainText, err := formatPlain(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mainText), "MAIN-TOP") || !strings.Contains(string(mainText), "SECOND-LINE") {
		t.Errorf("退出备用屏后主屏历史丢失: %q", mainText)
	}

	// 退出备用屏后再触发快照：恢复纯主屏输出且无备用屏残留。
	s.handleOutput([]byte("\x1b[?1049l\x1b[3;1HBACK-MAIN"))
	// flushedGen 存的是采集时的脏代数：等待推进到 feed4 之后的当前代数。
	want := s.rec.dirtyGen.Load()
	if !waitFlushedGen(s.rec, want, 3*time.Second) {
		t.Fatal("运行期周期检查点未二次落盘")
	}
	vt2 := readArchive(t, dir, s.id, ".vt.gz")
	if strings.Contains(string(vt2), "\x1b[?1049h") {
		t.Error("退出备用屏后的快照仍含备用屏切换")
	}
	txt2 := string(readArchive(t, dir, s.id, ".txt.gz"))
	if !strings.Contains(txt2, "MAIN-TOP") || !strings.Contains(txt2, "BACK-MAIN") {
		t.Errorf("主屏快照内容缺失: %q", txt2)
	}
	if regexp.MustCompile(`[0-9]`).MatchString(txt2) {
		t.Errorf("主屏纯文本快照残留备用屏内容: %q", txt2)
	}
}

// spec 011 §5.1-4：采集回调在 gridMu 临界区内复核脏代数——防抖到期又有新输出时
// 跳过本次格式化返回最新代数；final 直接采集最新状态。
func TestCaptureSnapshotRecheckInterlock(t *testing.T) {
	s, _ := newSnapshotSession(t, gridCols, gridRows, defaultSnapshotSchedule)
	s.handleOutput([]byte("A")) // gen 1
	res := s.captureSnapshot(1, false)
	if res.skipped || res.gen != 1 || !bytes.Contains(res.plain, []byte("A")) {
		t.Fatalf("采集(1,false) = %+v", res)
	}
	s.handleOutput([]byte("B")) // gen 2
	res = s.captureSnapshot(1, false)
	if !res.skipped || res.gen != 2 || res.vt != nil || res.plain != nil {
		t.Fatalf("新输出到达时应跳过采集: %+v", res)
	}
	res = s.captureSnapshot(1, true)
	if res.skipped || res.gen != 2 || !bytes.Contains(res.plain, []byte("B")) {
		t.Fatalf("final 采集应直接取最新状态: %+v", res)
	}
	res = s.captureSnapshot(2, false)
	if res.skipped || res.gen != 2 || !bytes.Contains(res.vt, []byte("B")) {
		t.Fatalf("expectedGen 已更新后应正常采集: %+v", res)
	}
}

// spec 011 §5.1-4：空闲会话零写盘；首次输出停止超过 settleDelay 后及时落盘；
// 多次检查点后不残留 *.tmp。
func TestRecordingIdleAndSettleCheckpoint(t *testing.T) {
	dir := t.TempDir()
	sched := snapshotSchedule{settleDelay: 120 * time.Millisecond, minInterval: 40 * time.Millisecond, maxInterval: 2 * time.Second}
	f := newFakeCapture(dir, "snap0", sched)
	t.Cleanup(f.r.close)

	time.Sleep(250 * time.Millisecond) // 空闲
	if n := f.calls.Load(); n != 0 {
		t.Fatalf("空闲期间采集了 %d 次", n)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("空闲期间写盘: %v %+v", err, entries)
	}

	f.r.markDirty()
	if !waitFlushedGen(f.r, 1, 2*time.Second) {
		t.Fatal("首次输出停止超过 settleDelay 后未落盘")
	}
	after := f.calls.Load()
	if vt := readArchive(t, dir, "snap0", ".vt.gz"); !bytes.Contains(vt, []byte("gen-1")) {
		t.Errorf("首次落盘内容 = %q", vt)
	}

	time.Sleep(300 * time.Millisecond) // 已收敛回归空闲：不再写盘
	if n := f.calls.Load(); n != after {
		t.Errorf("空闲期间额外采集 %d 次", n-after)
	}
	for _, e := range func() []os.DirEntry {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}() {
		if strings.Contains(e.Name(), ".tmp") {
			t.Errorf("残留临时文件 %s", e.Name())
		}
	}
}

// spec 011 §5.1-4：定时器到期临界点再到达新输出时复核脏代数，顺延防抖而不提前采集。
func TestRecordingSettleRecheckDefersCapture(t *testing.T) {
	dir := t.TempDir()
	sched := snapshotSchedule{settleDelay: 150 * time.Millisecond, minInterval: 10 * time.Millisecond, maxInterval: 2 * time.Second}
	f := newFakeCapture(dir, "snap0", sched)
	t.Cleanup(f.r.close)

	f.r.markDirty()                   // gen 1
	time.Sleep(75 * time.Millisecond) // 防抖窗口中段
	f.r.markDirty()                   // gen 2：到期临界点的新输出
	if !waitFlushedGen(f.r, 2, 2*time.Second) {
		t.Fatal("顺延防抖后未落盘")
	}
	time.Sleep(300 * time.Millisecond) // 已收敛回归空闲
	if n := f.calls.Load(); n != 1 {
		t.Errorf("到期复核应顺延防抖并只采集一次，实际 %d 次", n)
	}
	if vt := readArchive(t, dir, "snap0", ".vt.gz"); !bytes.Contains(vt, []byte("gen-2")) {
		t.Errorf("首落盘采集的是过期画面: %q", vt)
	}
}

// spec 011 §5.1-4：短时间内再次突发输出受 minInterval 节流，不频繁写盘。
func TestRecordingMinIntervalThrottlesFlush(t *testing.T) {
	dir := t.TempDir()
	sched := snapshotSchedule{settleDelay: 30 * time.Millisecond, minInterval: 250 * time.Millisecond, maxInterval: 2 * time.Second}
	f := newFakeCapture(dir, "snap0", sched)
	t.Cleanup(f.r.close)

	f.r.markDirty()
	if !waitFlushedGen(f.r, 1, time.Second) {
		t.Fatal("首次落盘未发生")
	}
	first := time.Now()
	f.r.markDirty()
	if !waitFlushedGen(f.r, 2, time.Second) {
		t.Fatal("节流后的落盘未发生")
	}
	if elapsed := time.Since(first); elapsed < 200*time.Millisecond {
		t.Errorf("minInterval 未生效：两次落盘间隔仅 %v", elapsed)
	}
}

// spec 011 §5.1-4：持续高频输出（间隔短于 settleDelay）仍会在 maxInterval 到期时落盘。
func TestRecordingMaxIntervalForcesFlush(t *testing.T) {
	dir := t.TempDir()
	sched := snapshotSchedule{settleDelay: 100 * time.Millisecond, minInterval: 10 * time.Millisecond, maxInterval: 400 * time.Millisecond}
	f := newFakeCapture(dir, "snap0", sched)
	t.Cleanup(f.r.close)

	start := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for i := 0; i < 40; i++ { // 约 1s 的持续输出，永不 settle
			f.r.markDirty()
			<-ticker.C
		}
	}()
	if !waitFlushedGen(f.r, 1, time.Second) {
		t.Fatal("持续输出下未按 maxInterval 兜底落盘")
	}
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond {
		t.Errorf("maxInterval 未生效：%v 即落盘", elapsed)
	}
	<-done
}

// spec 011 §5.1-6：部分失败与退避——.vt.gz 可写而 .txt.gz 被目录占坑：vt 成功但
// flushedGen 不前进、按 minInterval 退避不忙等；解除冲突后两份收敛到同一最新快照。
func TestRecordingPartialFailureBackoffAndConverge(t *testing.T) {
	dir := t.TempDir()
	id := "snap0"
	sched := snapshotSchedule{settleDelay: 40 * time.Millisecond, minInterval: 150 * time.Millisecond, maxInterval: 2 * time.Second}
	f := newFakeCapture(dir, id, sched)
	t.Cleanup(f.r.close)

	if err := os.Mkdir(filepath.Join(dir, id+".txt.gz"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.r.markDirty()
	if !waitFile(filepath.Join(dir, id+".vt.gz"), 2*time.Second) {
		t.Fatal(".vt.gz 未写入")
	}
	// .txt.gz 路径仍是被占坑的目录（归档文件未写入，路径未被破坏）。
	if info, err := os.Stat(filepath.Join(dir, id+".txt.gz")); err != nil || !info.IsDir() {
		t.Fatalf(".txt.gz 路径应仍是被占坑目录: %v", err)
	}
	if gen := f.r.flushedGen.Load(); gen != 0 {
		t.Errorf("部分失败后 flushedGen 前进到 %d，应保持不变", gen)
	}
	attempts := f.calls.Load()

	// 退避：约 2.5 个 minInterval 内重试次数有限（正确退避 ~2 次，忙等 ~9 次）。
	time.Sleep(375 * time.Millisecond)
	if grown := f.calls.Load() - attempts; grown > 5 {
		t.Errorf("写盘失败后未按 minInterval 退避：375ms 内重试 %d 次", grown)
	}

	// 解除冲突：两份收敛到同一最新代数。
	if err := os.Remove(filepath.Join(dir, id+".txt.gz")); err != nil {
		t.Fatal(err)
	}
	f.r.markDirty()
	if !waitFlushedGen(f.r, 1, 2*time.Second) {
		t.Fatal("解除冲突后未落盘")
	}
	genRe := regexp.MustCompile(`gen-(\d+)`)
	vt, txt := readArchive(t, dir, id, ".vt.gz"), readArchive(t, dir, id, ".txt.gz")
	mv, tv := genRe.FindSubmatch(vt), genRe.FindSubmatch(txt)
	if mv == nil || tv == nil || string(mv[1]) != string(tv[1]) {
		t.Errorf("两份归档未收敛到同一代数: vt=%q txt=%q", vt, txt)
	}
}

// spec 011 §5.1-4：写盘中并发尾标 + 关闭竞态——在采集之后、写盘完成之前的窗口内
// 写入唯一尾标并发起关闭，close() 返回后两份归档均包含该尾标。
func TestRecordingWriteDuringCloseIncludesTail(t *testing.T) {
	dir := t.TempDir()
	id := "snap0"
	sched := snapshotSchedule{settleDelay: 60 * time.Millisecond, minInterval: 10 * time.Millisecond, maxInterval: time.Second}
	f := newFakeCapture(dir, id, sched)
	t.Cleanup(f.r.close)

	var enteredOnce sync.Once
	entered := make(chan struct{})
	release := make(chan struct{})
	f.r.testHookPostCapture = func() {
		enteredOnce.Do(func() { close(entered) })
		<-release // 阻塞在采集之后、写盘完成之前
	}

	f.r.markDirty()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("首次采集未进入测试钩子")
	}
	// 写盘窗口内：写入唯一尾标并发起关闭。
	f.content.Store("initial-state|TAIL-MARK-8s5k")
	f.r.markDirty()
	closed := make(chan struct{})
	go func() {
		f.r.close()
		close(closed)
	}()
	close(release) // 放行被阻塞的写盘
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("close 未完成")
	}
	for _, ext := range []string{".vt.gz", ".txt.gz"} {
		data := readArchive(t, dir, id, ext)
		if !bytes.Contains(data, []byte("TAIL-MARK-8s5k")) {
			t.Errorf("%s 归档未包含写盘期间到达的尾标: %q", ext, data)
		}
	}
}

// spec 011 §5.1-1：零输出（fedBytes == 0）会话退出后不遗留任何历史文件。
func TestSnapshotZeroOutputCreatesNoFiles(t *testing.T) {
	s, dir := newSnapshotSession(t, gridCols, gridRows, defaultSnapshotSchedule)
	s.rec.close()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("零输出会话遗留历史文件: %+v", entries)
	}
}

// spec 011：gridFrozen 冻结切点本身直接拒收写网格的操作（而不仅是 finish 返回后
// grid == nil），且冻结后的最终采集仍然工作，归档只含冻结前内容。
func TestSessionFrozenGridRejectsWrites(t *testing.T) {
	s, dir := newSnapshotSession(t, gridCols, gridRows, defaultSnapshotSchedule)
	before := []byte("before-freeze-3f8k")
	s.handleOutput(before)

	s.gridMu.Lock()
	s.gridFrozen = true
	s.gridMu.Unlock()

	// 冻结窗口内：handleOutput / resize / syncScrollback 一律拒收（网格仍然存活）。
	s.handleOutput([]byte("frozen-mark-2v9d"))
	s.resize(100, 30)
	if err := s.syncScrollback(filepath.Join(dir, "settings.json"), nil); err == nil {
		t.Error("冻结后 syncScrollback 应被拒收")
	}
	if fed := s.fedBytes.Load(); fed != int64(len(before)) {
		t.Fatalf("冻结后仍发生写入: fedBytes=%d", fed)
	}
	if cols, rows := s.currentDims(); cols != gridCols || rows != gridRows {
		t.Errorf("冻结后尺寸被改变: %dx%d", cols, rows)
	}

	// 冻结切点后的最终采集不受影响。
	s.rec.close()
	for _, ext := range []string{".vt.gz", ".txt.gz"} {
		data := readArchive(t, dir, s.id, ext)
		if !bytes.Contains(data, before) {
			t.Errorf("%s 未包含冻结前输出", ext)
		}
		if bytes.Contains(data, []byte("frozen-mark-2v9d")) {
			t.Errorf("%s 包含了冻结后的写入", ext)
		}
	}
}

// spec 011 §5.1-5：在有输出会话上执行 syncScrollback（且值发生变化）触发脏标记
// 与重新采集。
func TestSessionSyncScrollbackMarksDirty(t *testing.T) {
	sched := snapshotSchedule{settleDelay: 100 * time.Millisecond, minInterval: 10 * time.Millisecond, maxInterval: 2 * time.Second}
	s, dir := newSnapshotSession(t, gridCols, gridRows, sched)
	s.handleOutput([]byte("scroll-content"))
	if !waitFlushedGen(s.rec, 1, 2*time.Second) {
		t.Fatal("首次检查点未落盘")
	}
	settings := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settings, []byte(`{"scrollback":500}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.syncScrollback(settings, nil); err != nil {
		t.Fatalf("syncScrollback = %v", err)
	}
	if !waitFlushedGen(s.rec, 2, 2*time.Second) {
		t.Error("回滚设置变更未触发重新采集")
	}
}

// spec 011 §5.1-6：历史目录不可写（0o500）时先前已落盘的快照完好保留，实时
// 会话不受影响。
func TestRecordingUnwritableDirPreservesExisting(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 用户下 0o500 目录仍可写，测试失去分辨力")
	}
	sched := snapshotSchedule{settleDelay: 80 * time.Millisecond, minInterval: 10 * time.Millisecond, maxInterval: 2 * time.Second}
	s, dir := newSnapshotSession(t, gridCols, gridRows, sched)
	s.handleOutput([]byte("before-readonly"))
	if !waitFlushedGen(s.rec, 1, 2*time.Second) {
		t.Fatal("首次落盘未发生")
	}
	vtBefore, err := os.ReadFile(filepath.Join(dir, s.id+".vt.gz"))
	if err != nil {
		t.Fatal(err)
	}
	txtBefore, err := os.ReadFile(filepath.Join(dir, s.id+".txt.gz"))
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	s.handleOutput([]byte("after-readonly")) // 实时网格不受影响
	if got := s.fedBytes.Load(); got != int64(len("before-readonly")+len("after-readonly")) {
		t.Fatalf("不可写目录影响了实时会话: fedBytes=%d", got)
	}
	s.rec.close() // 最终落盘失败仅记录日志，正常收尾
	if vtAfter, err := os.ReadFile(filepath.Join(dir, s.id+".vt.gz")); err != nil || !bytes.Equal(vtBefore, vtAfter) {
		t.Errorf("既有 .vt.gz 被破坏: %v", err)
	}
	if txtAfter, err := os.ReadFile(filepath.Join(dir, s.id+".txt.gz")); err != nil || !bytes.Equal(txtBefore, txtAfter) {
		t.Errorf("既有 .txt.gz 被破坏: %v", err)
	}
}

// spec 011 §5.1-6：history 路径被普通文件占坑（MkdirAll 必失败）时，真实
// newManager 启动不受阻。
func TestNewManagerHistoryBlockedStillStarts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LIMPET_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "history"), []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := newManager(launchDirect)
	if err != nil {
		t.Fatalf("history 被占坑时 newManager 失败: %v", err)
	}
	if info, err := os.Stat(m.workersDir); err != nil || !info.IsDir() {
		t.Errorf("workers 目录未创建: %v", err)
	}
}

// spec 011 §5.1-6：history 被普通文件占坑时，真实 worker 启动与实时会话 PTY
// 读写完全正常（录制只降级，不产生归档）。
func TestCLIWorkerHistoryBlockedStillStreams(t *testing.T) {
	paths, id, socket := cliTestWorker(t, "/bin/sh", "-c", "printf streamed")
	if err := os.WriteFile(paths.histDir, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	fc, ack, err := openWorker(socket, handshakeReq{Op: "start", UUID: id}, frameBudget)
	if err != nil || !ack.OK {
		t.Fatalf("start = %+v, %v", ack, err)
	}
	defer fc.close()
	_ = fc.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var output strings.Builder
	for {
		kind, body, err := fc.readFrame()
		if err != nil {
			t.Fatal(err)
		}
		if kind == ftExit {
			break
		}
		if kind == ftOutput {
			output.Write(body)
		}
	}
	if !strings.Contains(output.String(), "streamed") {
		t.Fatalf("实时会话 PTY 输出缺失: %q", output.String())
	}
	waitWorkerSocketGone(t, socket, 3*time.Second)
	// history 路径本身是普通文件：stat 返回 ENOTDIR 同样意味着没有归档落盘。
	if _, err := os.Stat(filepath.Join(paths.histDir, id+".vt.gz")); err == nil {
		t.Error("历史目录不可用时不应产生归档文件")
	}
}
