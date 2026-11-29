package main

// 稳态快照录制（spec 011）：不再逐批追加原始 PTY 字节流，而是由后台低频检查点
// 从 libghostty 双网格导出「去重后的回滚历史 + 当前屏」稳态快照，以两份 gzip 原子
// 覆盖落盘（<uuid>.vt.gz 彩色 VT + <uuid>.txt.gz 可检索纯文本），彻底消除 60fps TUI
// 动画重绘造成的体积爆炸。
//
// 热路径（handleOutput / resize / syncScrollback）只做 markDirty 原子脏标记；采集在
// gridMu 临界区内取走字节切片后立即释放，gzip 压缩与写盘全部在本协程锁外完成。
// close() 阻塞等待退出前的最终落盘，会话正常或强制结束前保证写完。

import (
	"bytes"
	"compress/gzip"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// snapshotSchedule 是检查点调度参数（spec 011 §2.2，生产默认值见
// defaultSnapshotSchedule；单测可注入毫秒级参数避免慢等待）：
//   - settleDelay：距最近一次有效脏标记经过该时长无新输出，视为画面稳态，触发检查点；
//   - minInterval：上次落盘完成时刻起算的最小重试/写盘间隔（首次落盘不受限）；
//   - maxInterval：自进入脏状态起算的最长兜底等待，持续输出永不 settle 时按此周期落盘。
type snapshotSchedule struct {
	settleDelay time.Duration
	minInterval time.Duration
	maxInterval time.Duration
}

var defaultSnapshotSchedule = snapshotSchedule{
	settleDelay: 5 * time.Second,
	minInterval: 30 * time.Second,
	maxInterval: 2 * time.Minute,
}

// captureResult 描述一次快照采集的结果。
type captureResult struct {
	vt, plain []byte // 采集到内容时的两份归档载荷（可能为空：无网格或零输出）
	gen       uint64 // 采集到（或跳过时最新看到）的脏代数
	skipped   bool   // true：防抖到期瞬间又有新输出到达，本次不采集，仅顺延防抖
	err       error
}

// recording 的脏代数（dirtyGen / flushedGen）供采集回调与测试原子读取；
// 其余状态仅 run 协程访问。提交与关闭由 session.finish 的调用顺序串行。
type recording struct {
	id       string
	histDir  string
	schedule snapshotSchedule
	// capture 采集归档载荷：expectedGen 为调度循环锁外看到的脏代数；final 表示
	// maxInterval 到期或退出最终落盘（直接采集最新状态，不再顺延防抖）。
	capture func(expectedGen uint64, final bool) captureResult

	dirtyGen   atomic.Uint64
	flushedGen atomic.Uint64

	wake      chan struct{} // 容量 1，永不关闭（仅关闭 stop），任何并发下发送都不阻塞
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once

	// testHookPostCapture 仅供单测注入：采集完成后、写盘开始前同步调用。
	testHookPostCapture func()

	// 以下仅 run 协程访问。
	lastSeenGen uint64    // 上次看见的脏代数（过期唤醒与到期复核的判据）
	dirtySince  time.Time // 进入脏状态的时刻（maxInterval 的起点）
	lastWake    time.Time // 最近一次有效脏标记的时刻（settleDelay 的起点）
	lastAttempt time.Time // 上次 flushOnce 完成时刻（minInterval 的起点）
}

func newRecording(id, histDir string, schedule snapshotSchedule, capture func(uint64, bool) captureResult) *recording {
	r := &recording{
		id: id, histDir: histDir, schedule: schedule, capture: capture,
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
	}
	go r.run()
	return r
}

// markDirty 仅执行原子递增脏代数与非阻塞唤醒：零内存分配、零磁盘 I/O、零通道
// 阻塞，且对 nil receiver 安全（方便不关注录制的单元测试）。
func (r *recording) markDirty() {
	if r == nil {
		return
	}
	r.dirtyGen.Add(1)
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// close 关闭 stop 并阻塞等待录制协程退出（含退出前的最终落盘）。
func (r *recording) close() {
	if r == nil {
		return
	}
	r.closeOnce.Do(func() {
		close(r.stop)
		<-r.done
	})
}

func (r *recording) run() {
	defer close(r.done)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	armed := false
	// rearm 按下次触发时刻 max(min(lastWake+settleDelay, dirtySince+maxInterval),
	// earliestAllowed) 重设周期定时器；lastAttempt 为零值（首次落盘）时不受
	// minInterval 限制。写入较慢或前一次失败时 minInterval 优先于 maxInterval
	// 生效，绝不忙等重试。
	rearm := func() {
		deadline := r.dirtySince.Add(r.schedule.maxInterval)
		if settle := r.lastWake.Add(r.schedule.settleDelay); settle.Before(deadline) {
			deadline = settle
		}
		if !r.lastAttempt.IsZero() {
			if earliest := r.lastAttempt.Add(r.schedule.minInterval); earliest.After(deadline) {
				deadline = earliest
			}
		}
		timer.Reset(time.Until(deadline))
		armed = true
	}

	for {
		if r.dirtyGen.Load() == r.flushedGen.Load() {
			// 空闲：清零脏时间戳并撤掉定时器，静默阻塞在 wake / stop 上，CPU 与
			// 磁盘 I/O 均为 0。先重读再清零的窗口由顶部的重读兜住（漏唤醒不会丢脏状态）。
			r.dirtySince, r.lastWake = time.Time{}, time.Time{}
			if armed {
				timer.Stop()
				armed = false
			}
			select {
			case <-r.wake:
			case <-r.stop:
				return
			}
			continue
		}
		if r.dirtySince.IsZero() {
			// 首次观察到脏状态：初始化防抖起点并排定首个检查点。
			now := time.Now()
			r.dirtySince, r.lastWake = now, now
			r.lastSeenGen = r.dirtyGen.Load()
			rearm()
		}
		select {
		case <-r.wake:
			// 过期残留的 1 槽唤醒脉冲不得无端推迟防抖：仅当前脏代数确实大于
			// lastSeenGen（真有新输出）才推进 lastSeenGen 与 lastWake。
			if cur := r.dirtyGen.Load(); cur > r.lastSeenGen {
				r.lastSeenGen = cur
				r.lastWake = time.Now()
				rearm()
			}
		case <-timer.C:
			armed = false
			now := time.Now()
			final := !now.Before(r.dirtySince.Add(r.schedule.maxInterval))
			if cur := r.dirtyGen.Load(); cur > r.lastSeenGen && !final {
				// 定时器到期复核：到期临界点恰有新输出（timer.C 与 wake 同时就绪，
				// 或锁外读之后又有新输出）时按新突发处理，重设防抖定时器，
				// 不提前采集刚更新的画面。
				r.lastSeenGen = cur
				r.lastWake = now
				rearm()
				continue
			}
			r.flushOnce(r.lastSeenGen, final)
			if !r.dirtySince.IsZero() {
				rearm()
			}
		case <-r.stop:
			// 跳过所有周期等待；本协程内没有在途 flushOnce，直接做最后一次
			// 同步采集与落盘（即使失败也记录日志后正常收尾）。
			if r.dirtyGen.Load() != r.flushedGen.Load() {
				r.flushOnce(0, true)
			}
			return
		}
	}
}

// flushOnce 执行一次采集与落盘。跳过（新输出到达）不算写盘尝试；其余无论成败都
// 记录 lastAttempt 并按最新脏代数重排调度：已收敛则回归空闲，否则以完成时刻为新的
// 防抖起点继续下一轮。
func (r *recording) flushOnce(expectedGen uint64, final bool) {
	res := r.capture(expectedGen, final)
	if res.skipped {
		r.lastSeenGen = res.gen
		r.lastWake = time.Now()
		return
	}
	if r.testHookPostCapture != nil {
		r.testHookPostCapture()
	}
	if res.err != nil {
		log.Printf("录制会话 %s 采集快照失败: %v", r.id, res.err)
	} else if r.writeFiles(res) {
		r.flushedGen.Store(res.gen)
	}
	r.lastAttempt = time.Now()
	cur := r.dirtyGen.Load()
	if cur == r.flushedGen.Load() {
		r.dirtySince, r.lastWake = time.Time{}, time.Time{}
	} else {
		r.dirtySince, r.lastWake = r.lastAttempt, r.lastAttempt
	}
	r.lastSeenGen = cur
}

// writeFiles 把两份载荷各自 gzip（DefaultCompression）后经 atomicWrite 原子覆盖写入
// 历史目录；两份独立尝试写入、任一失败不影响另一份，仅当全部写入成功才返回 true
// （调用方据此推进 flushedGen，允许两份文件暂时处于不同代数，后续写盘共同收敛）。
// 写盘前按需创建 history/（0o700），失败只降级录制并记录日志，不影响实时会话。
func (r *recording) writeFiles(res captureResult) bool {
	if len(res.vt) == 0 && len(res.plain) == 0 {
		return true // 无内容可写（如全程零输出）：不产生任何历史文件
	}
	if err := os.MkdirAll(r.histDir, 0o700); err != nil {
		log.Printf("录制会话 %s 创建历史目录 %s 失败: %v", r.id, r.histDir, err)
		return false
	}
	ok := true
	for _, f := range []struct {
		ext  string
		data []byte
	}{{".vt.gz", res.vt}, {".txt.gz", res.plain}} {
		path := filepath.Join(r.histDir, r.id+f.ext)
		data, err := gzipBytes(f.data)
		if err != nil {
			log.Printf("录制会话 %s 压缩 %s 失败: %v", r.id, path, err)
			ok = false
			continue
		}
		if err := atomicWrite(path, data); err != nil {
			log.Printf("录制会话 %s 写入 %s 失败: %v", r.id, path, err)
			ok = false
		}
	}
	return ok
}

// gzipBytes 用 Go 标准库 compress/gzip（DefaultCompression）压缩，不引入第三方依赖。
func gzipBytes(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
