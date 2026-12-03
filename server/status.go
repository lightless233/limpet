package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unsafe"

	"go.mitchellh.com/libghostty"
)

const (
	statusCapacity     = 256
	workingDebounce    = 200 * time.Millisecond
	foregroundInterval = time.Second
	statusSendBudget   = 300 * time.Millisecond
)

type statusEvent struct {
	report    libghostty.ProgramStatus
	prompt    bool
	reset     bool // overflow invalidates the entire record table
	rootClear bool // preserve the handoff gate when overflow discards a root clear
}

func (e statusEvent) boundary() bool {
	return e.reset || e.prompt || e.report.State == libghostty.ProgramStatusStateClear
}

type workerStatus struct {
	mu          sync.Mutex
	queue       [statusCapacity]statusEvent
	head, count int
	epoch       uint64
	queuedRev   uint64
	wake        chan struct{}
	activity    atomic.Int64
	activeWake  chan struct{}

	published  atomic.Pointer[statusSnapshot]
	sendWake   chan struct{}
	stop       chan struct{}
	done       chan struct{}
	cancelSend context.CancelFunc
	sent       chan struct{}
}

func newWorkerStatus() *workerStatus {
	return &workerStatus{
		wake: make(chan struct{}, 1), activeWake: make(chan struct{}, 1),
		sendWake: make(chan struct{}, 1), stop: make(chan struct{}),
		done: make(chan struct{}), sent: make(chan struct{}),
	}
}

func (s *workerStatus) noteActivity() {
	now := time.Now()
	if now.UnixNano()-s.activity.Swap(now.UnixNano()) >= int64(foregroundInterval) {
		select {
		case s.activeWake <- struct{}{}:
		default:
		}
	}
}

func (s *workerStatus) enqueue(e statusEvent) {
	s.mu.Lock()
	if s.count == len(s.queue) {
		if index := s.redundantWorking(e); index >= 0 {
			for i := index; i < s.count-1; i++ {
				s.queue[(s.head+i)%statusCapacity] = s.queue[(s.head+i+1)%statusCapacity]
			}
			s.count--
		} else {
			rootClear := e.report.State == libghostty.ProgramStatusStateClear && e.report.ID == ""
			for _, queued := range s.queue[:s.count] {
				rootClear = rootClear || queued.rootClear ||
					(queued.report.State == libghostty.ProgramStatusStateClear && queued.report.ID == "")
			}
			clear(s.queue[:])
			s.head, s.count = 0, 0
			s.epoch++
			e = statusEvent{reset: true, rootClear: rootClear}
		}
	}
	s.queue[(s.head+s.count)%statusCapacity] = e
	s.count++
	s.queuedRev++
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Keep the later working event in its original position. Any intervening
// report for that ID, or a clear/reset, ends the run eligible for merging.
func (s *workerStatus) redundantWorking(incoming statusEvent) int {
	latest := make(map[string]bool)
	if !incoming.boundary() {
		latest[incoming.report.ID] = incoming.report.State == libghostty.ProgramStatusStateWorking
	}
	for i := s.count - 1; i >= 0; i-- {
		e := s.queue[(s.head+i)%statusCapacity]
		if e.boundary() {
			clear(latest)
			continue
		}
		working := e.report.State == libghostty.ProgramStatusStateWorking
		if working && latest[e.report.ID] {
			return i
		}
		latest[e.report.ID] = working
	}
	return -1
}

func (s *workerStatus) snapshot() statusSnapshot {
	if p := s.published.Load(); p != nil {
		return *p
	}
	return statusSnapshot{}
}

func (s *workerStatus) start(ptmx *os.File, pid int, command, socketDir, id string, lastActive *atomic.Int64) {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancelSend = cancel
	go s.send(ctx, socketDir, id, lastActive)
	foreground := foregroundProcess{ptmx: ptmx, base: pid, shell: isShell(command), direct: harnessName(command) != ""}
	go s.run(&foreground, foregroundInterval, workingDebounce)
}

func (s *workerStatus) finish() {
	close(s.stop)
	s.cancelSend()
	<-s.done
	<-s.sent
}

func (s *workerStatus) send(ctx context.Context, socketDir, id string, lastActive *atomic.Int64) {
	defer close(s.sent)
	if socketDir == "" {
		return
	}
	base := filepath.Dir(socketDir)
	send := func(ctx context.Context, req controlRequest) {
		ctx, cancel := context.WithTimeout(ctx, statusSendBudget)
		defer cancel()
		_, err := cliControl(ctx, base, statusSendBudget, req)
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) &&
			!errors.Is(err, context.Canceled) && ctx.Err() != context.Canceled {
			log.Printf("worker %s 上报 %s 失败: %v", id, req.Op, err)
		}
	}
	var sent uint64
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-s.sendWake:
			if snapshot := s.snapshot(); snapshot.StatusSeq > sent && ctx.Err() == nil {
				sent = snapshot.StatusSeq
				send(ctx, controlRequest{Op: "status", UUID: id, statusSnapshot: snapshot})
			}
		}
	}
	<-s.done
	send(context.Background(), controlRequest{Op: "ended", UUID: id, LastActive: lastActive.Load()})
}

type statusRecord struct {
	report              libghostty.ProgramStatus
	rev, alertSeq       uint64
	sawWorkingSinceDone bool
}

type statusRecords struct {
	items         map[string]statusRecord
	rev, alertSeq uint64
}

func (r *statusRecords) apply(report libghostty.ProgramStatus) {
	id := report.ID
	if report.State == libghostty.ProgramStatusStateClear {
		if id == "" {
			clear(r.items)
		} else {
			for key := range r.items {
				if key == id || strings.HasPrefix(key, id+"/") {
					delete(r.items, key)
				}
			}
		}
		return
	}
	previous, exists := r.items[id]
	if !exists && len(r.items) == statusCapacity {
		var oldest string
		rev := r.rev + 1
		for key, record := range r.items {
			if record.rev < rev {
				oldest, rev = key, record.rev
			}
		}
		delete(r.items, oldest)
	}
	report.Message = cleanStatusMessage(report.Message)
	r.rev++
	record := statusRecord{report: report, rev: r.rev, sawWorkingSinceDone: previous.sawWorkingSinceDone}
	changedState := !exists || previous.report.State != report.State
	switch report.State {
	case libghostty.ProgramStatusStateWorking:
		record.sawWorkingSinceDone = true
	case libghostty.ProgramStatusStateDone:
		record.alertSeq = r.attention(previous, changedState || previous.sawWorkingSinceDone)
		record.sawWorkingSinceDone = false
	case libghostty.ProgramStatusStateBlocked:
		record.alertSeq = r.attention(previous, changedState || previous.report.Kind != report.Kind || previous.report.Message != report.Message)
	case libghostty.ProgramStatusStateError:
		record.alertSeq = r.attention(previous, changedState || previous.report.Message != report.Message)
	}
	r.items[id] = record
}

func (r *statusRecords) attention(previous statusRecord, changed bool) uint64 {
	if !changed {
		return previous.alertSeq
	}
	r.alertSeq++
	return r.alertSeq
}

var stateNames = map[libghostty.ProgramStatusState]string{
	libghostty.ProgramStatusStateIdle: "idle", libghostty.ProgramStatusStateWorking: "working",
	libghostty.ProgramStatusStateDone: "done", libghostty.ProgramStatusStateBlocked: "blocked",
	libghostty.ProgramStatusStateError: "error",
}

var statePriorities = map[libghostty.ProgramStatusState]int{
	libghostty.ProgramStatusStateIdle: 1, libghostty.ProgramStatusStateDone: 2,
	libghostty.ProgramStatusStateError: 3, libghostty.ProgramStatusStateWorking: 4,
	libghostty.ProgramStatusStateBlocked: 5,
}

var kindNames = map[libghostty.ProgramStatusKind]string{
	libghostty.ProgramStatusKindPermission: "permission",
	libghostty.ProgramStatusKindQuestion:   "question",
	libghostty.ProgramStatusKindAuth:       "auth",
}

func (r *statusRecords) representative() statusRecord {
	var best statusRecord
	priority := 0
	for _, record := range r.items {
		p := statePriorities[record.report.State]
		if p > priority || p == priority && record.rev > best.rev {
			best, priority = record, p
		}
	}
	for id := best.report.ID; best.report.App == "" && id != ""; {
		slash := strings.LastIndexByte(id, '/')
		id = id[:max(0, slash)]
		best.report.App = r.items[id].report.App
	}
	return best
}

func (r *statusRecords) snapshot(harness string) statusSnapshot {
	out := statusSnapshot{Harness: harness}
	if best := r.representative(); best.rev != 0 {
		report := best.report
		status := &harnessStatus{State: stateNames[report.State], Message: report.Message}
		if report.State == libghostty.ProgramStatusStateBlocked {
			status.Kind = kindNames[report.Kind]
		}
		if report.Progress >= 0 && report.Progress <= 100 {
			progress := int(report.Progress)
			status.Progress = &progress
		}
		out.Status, out.AttentionSeq = status, best.alertSeq
	} else if harness != "" {
		out.Status = &harnessStatus{State: "idle"}
	}
	return out
}

func cleanStatusMessage(raw string) string {
	var out []rune
	space := false
	for _, c := range raw {
		switch {
		case unicode.IsSpace(c):
			space = len(out) != 0
		case unicode.IsControl(c) || unicode.Is(unicode.Cf, c):
			continue
		default:
			if space {
				out = append(out, ' ')
				space = false
			}
			out = append(out, c)
			if len(out) > 120 {
				return strings.TrimRight(string(out[:119]), " ") + "…"
			}
		}
	}
	return string(out)
}

func statusEqual(a, b *harnessStatus) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.State == b.State && a.Kind == b.Kind && a.Message == b.Message &&
		(a.Progress == nil && b.Progress == nil ||
			a.Progress != nil && b.Progress != nil && *a.Progress == *b.Progress)
}

func (s *workerStatus) publish(snapshot, previous statusSnapshot, now time.Time, epoch uint64) {
	if snapshot.Harness == previous.Harness && snapshot.AttentionSeq == previous.AttentionSeq &&
		statusEqual(snapshot.Status, previous.Status) {
		return
	}
	snapshot.StatusSeq = previous.StatusSeq + 1
	if snapshot.Status != nil {
		status := *snapshot.Status
		status.UpdatedAt = now.UnixMilli()
		snapshot.Status = &status
	}
	s.mu.Lock()
	if epoch != s.epoch {
		s.mu.Unlock()
		return
	}
	s.published.Store(&snapshot)
	s.mu.Unlock()
	select {
	case s.sendWake <- struct{}{}:
	default:
	}
}

func (s *workerStatus) run(foreground *foregroundProcess, interval, debounce time.Duration) {
	defer close(s.done)
	records := statusRecords{items: make(map[string]statusRecord)}
	var suppressedGroup int
	var epoch uint64
	var workingSince time.Time
	workingTimer := time.NewTimer(time.Hour)
	workingTimer.Stop()
	defer workingTimer.Stop()
	var workingTick <-chan time.Time
	poll := time.NewTimer(time.Hour)
	poll.Stop()
	defer poll.Stop()
	var pollTick <-chan time.Time

	checkForeground := func(prompt bool, duringEvent bool) bool {
		s.mu.Lock()
		rev := s.queuedRev
		pending := s.count != 0
		s.mu.Unlock()
		if pending && !duringEvent {
			return false
		}
		current := foreground.inspect()
		s.mu.Lock()
		fresh := rev == s.queuedRev
		s.mu.Unlock()
		if !fresh {
			return false
		}
		previous := foreground.current
		foreground.current = current
		changed := current.group != previous.group || current.name != previous.name
		if current.group != 0 && current.group != suppressedGroup {
			suppressedGroup = 0
		}
		if current.shell && (prompt || changed && previous.group != 0) ||
			previous.name != "" && changed {
			clear(records.items)
		}
		return true
	}
	update := func() {
		now := time.Now()
		harness := foreground.current.name
		if suppressedGroup != 0 {
			harness = ""
		}
		snapshot, previous := records.snapshot(harness), s.snapshot()
		if snapshot.Status != nil && snapshot.Status.State == "working" &&
			(previous.Status == nil || previous.Status.State != "working") {
			if workingSince.IsZero() {
				workingSince = now
				workingTimer.Reset(debounce)
				workingTick = workingTimer.C
			}
			if now.Sub(workingSince) < debounce {
				snapshot.Status, snapshot.AttentionSeq = previous.Status, previous.AttentionSeq
				s.publish(snapshot, previous, now, epoch)
				return
			}
		}
		workingSince = time.Time{}
		workingTimer.Stop()
		workingTick = nil
		if snapshot.Status != nil && previous.Status != nil &&
			snapshot.Status.State == "working" && previous.Status.State == "working" &&
			snapshot.Status.Progress != nil && previous.Status.Progress != nil &&
			*snapshot.Status.Progress != 0 && *snapshot.Status.Progress != 100 &&
			snapshot.Harness == previous.Harness && snapshot.Status.Message == previous.Status.Message {
			delta := *snapshot.Status.Progress - *previous.Status.Progress
			if delta > -5 && delta < 5 && now.Sub(time.UnixMilli(previous.Status.UpdatedAt)) < 500*time.Millisecond {
				snapshot.Status.Progress = previous.Status.Progress
			}
		}
		s.publish(snapshot, previous, now, epoch)
	}
	if foreground.direct {
		checkForeground(false, true)
		update()
		poll.Reset(interval)
		pollTick = poll.C
	}
	for {
		select {
		case <-s.stop:
			return
		case <-s.activeWake:
			if pollTick == nil && (foreground.shell || foreground.direct) {
				poll.Reset(interval)
				pollTick = poll.C
			}
		case <-pollTick:
			checkForeground(false, false)
			update()
			current := foreground.current
			recent := time.Since(time.Unix(0, s.activity.Load())) < 2*interval
			active := len(records.items) > 0 || current.name != "" || current.wrapper || recent
			if foreground.shell && active || foreground.direct && (active || current.group != foreground.base || suppressedGroup != 0) {
				poll.Reset(interval)
			} else {
				pollTick = nil
			}
		case <-workingTick:
			workingTick = nil
			// Apply earlier queued clear/terminal states before flushing a debounce.
			s.mu.Lock()
			empty := s.count == 0
			s.mu.Unlock()
			if empty {
				update()
			}
		case <-s.wake:
			for {
				select {
				case <-s.stop:
					return
				default:
				}
				s.mu.Lock()
				if s.count == 0 {
					s.mu.Unlock()
					break
				}
				e := s.queue[s.head]
				epoch = s.epoch
				s.queue[s.head] = statusEvent{}
				s.head = (s.head + 1) % statusCapacity
				s.count--
				s.mu.Unlock()
				if e.reset {
					clear(records.items)
					workingSince = time.Time{}
				}
				switch {
				case e.prompt:
					checkForeground(true, true)
				case e.reset || e.report.State == libghostty.ProgramStatusStateClear:
					if !e.reset {
						records.apply(e.report)
					}
					if (e.rootClear || !e.reset && e.report.ID == "") && foreground.current.name != "" {
						suppressedGroup = foreground.current.group
					}
				default:
					if (suppressedGroup != 0 || foreground.current.name == "") &&
						checkForeground(false, true) && foreground.current.name != "" {
						suppressedGroup = 0
					}
					records.apply(e.report)
				}
				update()
			}
		}
	}
}

type foregroundIdentity struct {
	group, pid     int
	name           string
	shell, wrapper bool
}

type foregroundProcess struct {
	ptmx          *os.File
	base          int
	shell, direct bool
	current       foregroundIdentity
}

func isShell(name string) bool {
	switch name {
	case "bash", "zsh", "sh", "dash", "ksh", "fish":
		return true
	}
	return false
}

func harnessName(name string) string {
	switch name {
	case "agy", "codex":
		return name
	}
	return ""
}

func (f *foregroundProcess) inspect() foregroundIdentity {
	raw, err := f.ptmx.SyscallConn()
	if err != nil {
		return foregroundIdentity{}
	}
	var group int32
	var errno syscall.Errno
	err = raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&group)))
	})
	if err != nil || errno != 0 || group <= 0 {
		return foregroundIdentity{}
	}
	previous := f.current
	if previous.group == int(group) && !previous.wrapper {
		if previous.shell {
			return previous
		}
		if previous.name != "" {
			if _, err := os.Stat("/proc/" + strconv.Itoa(previous.pid)); err == nil {
				return previous
			}
		}
	}
	next := foregroundIdentity{group: int(group)}
	comm, err := os.ReadFile("/proc/" + strconv.Itoa(next.group) + "/comm")
	if err == nil {
		name := strings.TrimSpace(string(comm))
		if harness := harnessName(name); harness != "" {
			next.name, next.pid = harness, next.group
			return next
		}
		next.shell = isShell(name) && next.group == f.base && f.shell
		next.wrapper = name == "node" || name == "nodejs" || name == "bun" || name == "deno"
		if f.direct && next.group == f.base && isShell(name) {
			next.wrapper = true // the Web preset still needs to exec its target
		}
		if next.shell {
			return next
		}
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return next
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == next.group {
			continue
		}
		pgrp, err := syscall.Getpgid(pid)
		if err != nil || pgrp != next.group {
			continue
		}
		comm, err := os.ReadFile("/proc/" + entry.Name() + "/comm")
		if err == nil {
			if name := harnessName(strings.TrimSpace(string(comm))); name != "" {
				next.pid, next.name, next.wrapper = pid, name, false
				break
			}
		}
	}
	return next
}
