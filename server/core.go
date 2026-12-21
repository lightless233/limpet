package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
)

const (
	coreData byte = iota
	coreCredit
	coreClose
	coreResize
	coreAutomatic  = 6
	maxCorePayload = 32 << 20
)

var localID = regexp.MustCompile("^t[0-9a-z]+$")
var errOffline = errors.New("herdr-core 不可用，请确认 hc server 正在运行")
var errMissing = errors.New("会话不存在")

func coreSocket() string {
	if path := os.Getenv("LIMPET_HERDR_SOCKET"); path != "" {
		return path
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	return filepath.Join(dir, "herdr-core/default.sock")
}

type coreTerminal struct {
	Address, State, Parent, Template, Name, Cwd, Title string
	Argv                                               []string
	Labels                                             map[string]string
	DieWithParent                                      bool  `json:"die_with_parent"`
	CreatedMS                                          int64 `json:"created_ms"`
	StatusMS                                           int64 `json:"status_ms"`
	FinishedMS                                         int64 `json:"finished_ms"`
	Turn                                               uint64
	Cols, Rows                                         uint16
	Foreground                                         struct {
		Name, Cwd string
		PID       int
		Argv      []string
	}
	Status *struct {
		State, Kind, App, Msg, Title string
		Progress                     *int
	}
	FirstMessage *struct {
		Sent   bool   `json:"sent"`
		Reason string `json:"reason,omitempty"`
	} `json:"first_message"`
}

func (t coreTerminal) localLive() bool { return localID.MatchString(t.Address) && t.State == "live" }

func (t coreTerminal) cwd() string {
	if t.Foreground.Cwd != "" {
		return t.Foreground.Cwd
	}
	return t.Cwd
}

type coreFrame struct {
	channel uint32
	kind    byte
	data    []byte
}

type coreConn struct {
	net.Conn
	reader  *bufio.Reader
	writeMu sync.Mutex
}

func (c *coreConn) read() (coreFrame, error) {
	var h [9]byte
	if _, err := io.ReadFull(c.reader, h[:]); err != nil {
		return coreFrame{}, err
	}
	n := binary.LittleEndian.Uint32(h[5:])
	if n > maxCorePayload {
		return coreFrame{}, fmt.Errorf("herdr-core 帧过大: %d", n)
	}
	f := coreFrame{binary.LittleEndian.Uint32(h[:]), h[4], make([]byte, n)}
	_, err := io.ReadFull(c.reader, f.data)
	return f, err
}

func (c *coreConn) send(ch uint32, kind byte, data []byte) error {
	var h [9]byte
	binary.LittleEndian.PutUint32(h[:], ch)
	h[4] = kind
	binary.LittleEndian.PutUint32(h[5:], uint32(len(data)))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	parts := net.Buffers{h[:], data}
	_, err := parts.WriteTo(c.Conn)
	if err != nil {
		c.Close()
	}
	return err
}

func (c *coreConn) credit(f coreFrame) error {
	return c.send(f.channel, coreCredit, binary.LittleEndian.AppendUint32(nil, uint32(len(f.data))))
}

type coreReply struct {
	ID     uint64
	Result json.RawMessage
	Error  *struct {
		Message string
		Data    struct{ Kind string }
	}
}

func (r coreReply) decode(dst any) error {
	if r.Error != nil {
		if r.Error.Data.Kind == "not_found" {
			return errMissing
		}
		return fmt.Errorf("herdr-core %s: %s", r.Error.Data.Kind, r.Error.Message)
	}
	if len(r.Result) == 0 || string(r.Result) == "null" {
		return errors.New("herdr-core 缺少 RPC 结果")
	}
	return json.Unmarshal(r.Result, dst)
}

type params map[string]any

func requestBytes(id uint64, method string, p params) ([]byte, error) {
	b, err := json.Marshal(params{"jsonrpc": "2.0", "id": id, "method": method, "params": p})
	return append(b, '\n'), err
}

// 先以 JSON 行协商，再切换到 framed。保留 reader 中已预读的帧。
func dialCore(ctx context.Context, path string) (*coreConn, error) {
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	c := &coreConn{Conn: conn, reader: bufio.NewReaderSize(conn, 64<<10)}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	hello, _ := requestBytes(1, "hello", params{"framed": true, "generation": 1})
	var reply coreReply
	var result struct {
		Framed     bool
		Generation int
	}
	if _, err = conn.Write(hello); err == nil {
		var line []byte
		if line, err = c.reader.ReadSlice('\n'); err == nil {
			err = json.Unmarshal(line, &reply)
		}
	}
	if err == nil {
		err = reply.decode(&result)
	}
	if err == nil && (!result.Framed || result.Generation != 1 || reply.ID != 1) {
		err = errors.New("herdr-core 握手不匹配")
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

// subscribe 和 attach 均为各自连接上的首个 framed RPC。
func (c *coreConn) openStream(method string, p params, dst any) error {
	b, err := requestBytes(2, method, p)
	if err != nil {
		return err
	}
	if err = c.send(0, coreData, b); err != nil {
		return err
	}
	f, err := c.read()
	if err != nil {
		return err
	}
	var r coreReply
	if err = json.Unmarshal(f.data, &r); err != nil {
		return err
	}
	if f.channel != 0 || f.kind != coreData || r.ID != 2 {
		return errors.New("herdr-core 通道应答不匹配")
	}
	if err = r.decode(dst); err != nil {
		return err
	}
	return c.SetDeadline(time.Time{})
}

type coreSnapshot struct {
	Channel   uint32
	Seq       uint64
	Terminals []coreTerminal
}

type coreEvent struct {
	Seq            uint64
	Terminal, Type string
	Data           json.RawMessage
	Terminals      []coreTerminal
}

type coreClient struct {
	*coreConn
	mu      sync.Mutex
	next    uint64
	pending map[uint64]chan coreReply
	done    chan struct{}
}

func (c *coreClient) call(ctx context.Context, method string, p params, out any) error {
	if c == nil {
		return errOffline
	}
	c.mu.Lock()
	c.next++
	id := c.next
	response := make(chan coreReply, 1)
	c.pending[id] = response
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.pending, id); c.mu.Unlock() }()
	b, err := requestBytes(id, method, p)
	if err != nil {
		return err
	}
	if err = c.send(0, coreData, b); err != nil {
		log.Printf("%s: %v", method, err)
		return errOffline
	}
	timeout := 5 * time.Second
	if method == "terminal.run" {
		timeout = 2 * time.Minute
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-response:
		return r.decode(out)
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return errOffline
	case <-timer.C:
		log.Printf("herdr-core %s 超时", method)
		return errOffline
	}
}

func (c *coreClient) list(ctx context.Context, all bool) ([]coreTerminal, error) {
	var result coreSnapshot
	if err := c.call(ctx, "terminal.list", params{"all": all}, &result); err != nil {
		return nil, err
	}
	if result.Terminals == nil {
		return nil, errors.New("herdr-core 缺少 terminals")
	}
	local := result.Terminals[:0]
	for _, t := range result.Terminals {
		if localID.MatchString(t.Address) && (all || t.State == "live") {
			local = append(local, t)
		}
	}
	return local, nil
}

func (c *coreClient) get(ctx context.Context, id string) (coreTerminal, error) {
	var t coreTerminal
	if c == nil {
		return t, errOffline
	}
	if !localID.MatchString(id) {
		return t, errMissing
	}
	err := c.call(ctx, "terminal.get", params{"terminal": id}, &t)
	if err == nil && t.Address != id {
		err = errMissing
	}
	return t, err
}

func (c *coreClient) kill(ctx context.Context, id string) error {
	t, err := c.get(ctx, id)
	if err != nil || t.State == "finished" {
		return err
	}
	if !t.localLive() {
		return errMissing
	}
	var result coreTerminal
	if err = c.call(ctx, "terminal.kill", params{"terminal": id}, &result); err != nil {
		return err
	}
	if result.Address != id {
		return fmt.Errorf("terminal.kill 返回地址不符: %q", result.Address)
	}
	return nil
}

type coreTemplate struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Error       string `json:"error,omitempty"`
}

func (c *coreClient) templates(ctx context.Context) ([]coreTemplate, error) {
	var result struct{ Templates []coreTemplate }
	err := c.call(ctx, "templates.list", params{}, &result)
	if err == nil && result.Templates == nil {
		err = errors.New("herdr-core 缺少 templates")
	}
	return slices.DeleteFunc(result.Templates, func(t coreTemplate) bool { return t.Error != "" }), err
}

type coreAttach struct {
	Channel             uint32
	Terminal            coreTerminal
	ResizeNotifications bool `json:"resize_notifications"`
	AutomaticInput      bool `json:"automatic_input"`
}

func attachCore(ctx context.Context, path string, t coreTerminal, history int) (*coreConn, coreAttach, error) {
	var a coreAttach
	c, err := dialCore(ctx, path)
	if err != nil {
		log.Printf("attach: %v", err)
		return nil, a, errOffline
	}
	err = c.openStream("terminal.attach", params{"terminal": t.Address, "cols": t.Cols, "rows": t.Rows, "history": history, "observe": false, "resumed": true, "resize_notifications": true}, &a)
	if err != nil || a.Channel == 0 || a.Terminal.Address != t.Address || !a.Terminal.localLive() {
		c.Close()
		if errors.Is(err, errMissing) || a.Terminal.State == "finished" {
			return nil, a, errMissing
		}
		log.Printf("attach %s 失败: %v", t.Address, err)
		return nil, a, errOffline
	}
	return c, a, nil
}

type coreObserver interface {
	snapshot(*coreClient, coreSnapshot)
	change(coreEvent)
	offline()
}

func supervise(ctx context.Context, path string, observer coreObserver) {
	delay := time.Second
	for ctx.Err() == nil {
		c, err := dialCore(ctx, path)
		if err == nil {
			stop := context.AfterFunc(ctx, func() { c.Close() })
			var snap coreSnapshot
			err = c.openStream("events.subscribe", params{}, &snap)
			if err == nil && (snap.Channel == 0 || snap.Terminals == nil) {
				err = errors.New("订阅快照不完整")
			}
			if err == nil {
				client := &coreClient{coreConn: c, next: 2, pending: make(map[uint64]chan coreReply), done: make(chan struct{})}
				observer.snapshot(client, snap)
				delay = time.Second
				err = client.consume(snap, observer)
				close(client.done)
				observer.offline()
			}
			stop()
			c.Close()
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("herdr-core: %v，%s 后重连", err, delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(15*time.Second, delay*2)
	}
}

func (c *coreClient) consume(snap coreSnapshot, observer coreObserver) error {
	var partial []byte
	missed := false
	seq := snap.Seq
	for {
		c.SetReadDeadline(time.Now().Add(45 * time.Second))
		f, err := c.read()
		if err != nil {
			return err
		}
		if f.channel == 0 && f.kind == coreData {
			var reply coreReply
			if err = json.Unmarshal(f.data, &reply); err != nil {
				return err
			}
			c.mu.Lock()
			response := c.pending[reply.ID]
			delete(c.pending, reply.ID)
			c.mu.Unlock()
			if response != nil {
				response <- reply
			}
			continue
		}
		if f.channel != snap.Channel || f.kind != coreData {
			return fmt.Errorf("订阅通道异常 channel=%d kind=%d", f.channel, f.kind)
		}
		partial = append(partial, f.data...)
		for {
			line, rest, ok := bytes.Cut(partial, []byte{'\n'})
			if !ok {
				break
			}
			partial = rest
			var msg struct {
				Method string
				Params coreEvent
			}
			if err = json.Unmarshal(line, &msg); err != nil {
				return err
			}
			e := msg.Params
			switch msg.Method {
			case "missed", "snapshot", "heartbeat":
				e.Type = msg.Method
			}
			switch e.Type {
			case "heartbeat":
				continue
			case "missed":
				missed = true
			case "snapshot":
				if e.Terminals == nil && len(e.Data) > 0 {
					var fresh coreSnapshot
					if err = json.Unmarshal(e.Data, &fresh); err != nil {
						return err
					}
					e.Terminals = fresh.Terminals
					if fresh.Seq != 0 {
						e.Seq = fresh.Seq
					}
				}
				if e.Terminals == nil {
					return errors.New("缺少对账快照")
				}
				seq = e.Seq
				observer.snapshot(c, coreSnapshot{snap.Channel, seq, e.Terminals})
				missed = false
			default:
				if missed || e.Seq <= seq {
					continue
				}
				seq = e.Seq
				if localID.MatchString(e.Terminal) {
					observer.change(e)
				}
			}
		}
		if len(partial) > maxCorePayload {
			return errors.New("订阅事件过大")
		}
		if err = c.credit(f); err != nil {
			return err
		}
	}
}
