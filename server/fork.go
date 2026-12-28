package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type terminalIdentity struct {
	harness        string
	agyPID         int
	conversationID string
	ancestors      []string
}

type forkStamp struct {
	dbTime, walTime int64
	dbSize, walSize int64
	walExists       bool
}

type forkEntry struct {
	stamp     forkStamp
	ancestors []string
}

type forkSource struct {
	dir     string
	probe   func(int) (string, int)
	mu      sync.Mutex
	entries map[string]forkEntry
}

func newForkSource() *forkSource {
	dir := os.Getenv("LIMPET_ANTIGRAVITY_DIR")
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, ".gemini", "antigravity-cli")
		}
	}
	if dir != "" {
		dir, _ = filepath.Abs(dir)
	}
	return &forkSource{dir: dir, probe: foregroundHarness, entries: make(map[string]forkEntry)}
}

var forkUUID = regexp.MustCompile("^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$")
var safeConversation = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]{3,127}$")

func validConversation(s string) bool {
	return safeConversation.MatchString(s) && !strings.Contains(s, "..")
}

func conversationFromArgs(args []string) string {
	for i, arg := range args {
		flag, value, inline := strings.Cut(arg, "=")
		switch flag {
		case "--":
			return ""
		case "--conversation", "-r", "--resume":
			if !inline && i+1 < len(args) {
				value = args[i+1]
			}
			if validConversation(value) {
				return value
			}
		}
	}
	return ""
}

func conversationID(dir, proc string, t coreTerminal) string {
	// Only use a unique candidate at each priority, independent of fd order.
	var lock, db string
	entries, _ := os.ReadDir(filepath.Join(proc, "fd"))
	for _, entry := range entries {
		path, err := os.Readlink(filepath.Join(proc, "fd", entry.Name()))
		if err != nil {
			continue
		}
		var candidate *string
		var suffix string
		switch filepath.Dir(path) {
		case filepath.Join(dir, "presence"):
			candidate, suffix = &lock, ".lock"
		case filepath.Join(dir, "conversations"):
			candidate, suffix = &db, ".db"
		default:
			continue
		}
		sid, ok := strings.CutSuffix(filepath.Base(path), suffix)
		if !ok || !forkUUID.MatchString(sid) {
			continue
		}
		if *candidate != "" && *candidate != sid {
			*candidate = "ambiguous"
		} else {
			*candidate = sid
		}
	}
	for _, sid := range []string{lock, db} {
		if forkUUID.MatchString(sid) {
			return sid
		}
	}
	raw, _ := os.ReadFile(filepath.Join(proc, "cmdline"))
	for _, args := range [][]string{strings.Split(string(raw), "\x00"), t.Foreground.Argv, t.Argv} {
		if sid := conversationFromArgs(args); sid != "" {
			return sid
		}
	}
	switch strings.ToLower(strings.TrimSpace(t.Labels["herdr.session_app"])) {
	case "", "agy", "antigravity":
		if sid := strings.TrimSpace(t.Labels["herdr.session_id"]); validConversation(sid) {
			return sid
		}
	}
	return ""
}

func (f *forkSource) resolve(ctx context.Context, t coreTerminal) terminalIdentity {
	harness, pid := f.probe(t.Foreground.PID)
	identity := terminalIdentity{harness: harness, agyPID: pid}
	if harness == "agy" && f.dir != "" {
		identity.conversationID = conversationID(f.dir, "/proc/"+strconv.Itoa(pid), t)
		if identity.conversationID != "" {
			identity.ancestors = f.read(ctx, identity.conversationID)
		}
	}
	return identity
}

func (f *forkSource) read(ctx context.Context, sid string) []string {
	path := filepath.Join(f.dir, "conversations", sid+".db")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	stamp := forkStamp{dbTime: info.ModTime().UnixNano(), dbSize: info.Size()}
	if wal, err := os.Stat(path + "-wal"); err == nil {
		stamp.walExists = true
		stamp.walTime = wal.ModTime().UnixNano()
		stamp.walSize = wal.Size()
	} else if !os.IsNotExist(err) {
		return nil
	}
	f.mu.Lock()
	entry, hit := f.entries[sid]
	f.mu.Unlock()
	if hit && entry.stamp == stamp {
		return entry.ancestors
	}

	query := url.Values{"mode": {"ro"}, "_pragma": {"query_only(ON)", "busy_timeout(25)"}}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	rows, err := db.QueryContext(ctx, "SELECT data FROM parent_references ORDER BY idx ASC")
	if err != nil {
		return nil
	}
	defer rows.Close()
	seen := map[string]bool{sid: true}
	var ancestors []string
	for rows.Next() {
		var data []byte
		if rows.Scan(&data) != nil {
			return nil
		}
		parent := parentReference(data)
		if parent == "" {
			return nil
		}
		if !seen[parent] {
			ancestors = append(ancestors, parent)
			seen[parent] = true
		}
	}
	if rows.Err() != nil {
		return nil
	}
	f.mu.Lock()
	f.entries[sid] = forkEntry{stamp, ancestors}
	f.mu.Unlock()
	return ancestors
}

// Decode only the top-level conversation_id. Track protobuf groups iteratively.
func parentReference(data []byte) string {
	var parent string
	var groups []uint64
	for len(data) > 0 {
		tag, n := binary.Uvarint(data)
		field, wire := tag>>3, tag&7
		if n <= 0 || field == 0 || field >= (1<<29) {
			return ""
		}
		data = data[n:]
		target := len(groups) == 0 && field == 6
		if target && wire != 2 {
			return ""
		}
		var size uint64
		switch wire {
		case 0:
			_, n = binary.Uvarint(data)
			if n <= 0 {
				return ""
			}
			size = uint64(n)
		case 1:
			size = 8
		case 2:
			size, n = binary.Uvarint(data)
			if n <= 0 {
				return ""
			}
			data = data[n:]
		case 3:
			groups = append(groups, field)
		case 4:
			if len(groups) == 0 || groups[len(groups)-1] != field {
				return ""
			}
			groups = groups[:len(groups)-1]
		case 5:
			size = 4
		default:
			return ""
		}
		if size > uint64(len(data)) {
			return ""
		}
		if target {
			parent = string(data[:size])
			if !forkUUID.MatchString(parent) {
				return ""
			}
		}
		data = data[size:]
	}
	if len(groups) > 0 {
		return ""
	}
	return parent
}
