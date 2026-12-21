package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"
)

func displayCwd(cwd, home string) string {
	if home != "" {
		home = filepath.Clean(home)
		if cwd == home {
			return "~"
		}
		if suffix, ok := strings.CutPrefix(cwd, strings.TrimRight(home, "/")+"/"); ok {
			return "~/" + suffix
		}
	}
	return cwd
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

// 只沿已知包装进程向下查找，不信任终端自己上报的 OSC app。
func foregroundHarness(pid int) string {
	if pid <= 0 {
		return ""
	}
	queue := []int{pid}
	seen := map[int]bool{}
	for len(queue) > 0 {
		pid, queue = queue[0], queue[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		dir := "/proc/" + strconv.Itoa(pid)
		comm, err := os.ReadFile(dir + "/comm")
		if err != nil {
			continue
		}
		name := strings.TrimSpace(string(comm))
		if h := harnessName(name); h != "" {
			return h
		}
		if !isShell(name) && name != "node" && name != "nodejs" && name != "limpet" && name != "limpet-server" {
			continue
		}
		if name == "node" || name == "nodejs" {
			cmd, _ := os.ReadFile(dir + "/cmdline")
			args := strings.Split(string(cmd), "\x00")
			if len(args) > 1 {
				if h := harnessName(strings.TrimSuffix(filepath.Base(args[1]), ".js")); h != "" {
					return h
				}
			}
		}
		tasks, _ := os.ReadDir(dir + "/task")
		for _, task := range tasks {
			children, _ := os.ReadFile(dir + "/task/" + task.Name() + "/children")
			for _, child := range strings.Fields(string(children)) {
				if n, err := strconv.Atoi(child); err == nil {
					queue = append(queue, n)
				}
			}
		}
	}
	return ""
}

type sessionView struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Template   string    `json:"template,omitempty"`
	Created    time.Time `json:"created"`
	LastActive time.Time `json:"lastActive"`
	Attached   bool      `json:"attached"`
	eventStatus
}

func seenSeq(t coreTerminal) uint64 {
	n, err := strconv.ParseUint(t.Labels["herdr.seen"], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func projectTerminal(t coreTerminal, custom string) sessionView {
	home, _ := os.UserHomeDir()
	v := sessionView{ID: t.Address, eventStatus: eventStatus{Cwd: displayCwd(t.cwd(), home)}, Template: t.Template, Created: time.UnixMilli(t.CreatedMS).UTC()}
	v.LastActive = v.Created
	v.Parent = t.Parent
	v.SeenSeq = seenSeq(t)
	v.Harness = foregroundHarness(t.Foreground.PID)
	v.Cmd = v.Harness
	if v.Cmd == "" {
		name, args := t.Foreground.Name, t.Foreground.Argv
		switch {
		case (name == "node" || name == "nodejs" || name == "bun" || name == "bunx" || name == "deno") && len(args) > 1 && !strings.HasPrefix(args[1], "-"):
			v.Cmd = filepath.Base(args[1])
		case isShell(name) && len(args) > 2 && strings.HasSuffix(args[1], "c"):
			command := strings.Fields(strings.TrimPrefix(strings.TrimSpace(args[2]), "exec "))
			if len(command) > 0 {
				v.Cmd = filepath.Base(command[0])
			}
		case name != "" && name != "limpet" && name != "limpet-server":
			v.Cmd = filepath.Base(name)
		}
		if v.Cmd == "" {
			if len(t.Argv) > 0 {
				v.Cmd = filepath.Base(t.Argv[0])
			} else {
				v.Cmd = name
			}
		}
	}
	title := ""
	if s := t.Status; s != nil {
		title = s.Title
		v.Status = &harnessStatus{State: s.State, Kind: s.Kind, App: cleanStatusMessage(s.App), Message: cleanStatusMessage(s.Msg), Progress: s.Progress, UpdatedAt: t.StatusMS}
		switch s.State {
		case "done", "blocked", "error":
			v.AttentionSeq = t.Turn
			fallthrough
		case "working":
			v.LastActive = time.UnixMilli(max(t.CreatedMS, t.StatusMS)).UTC()
		}
	} else if v.Harness != "" {
		v.Status = &harnessStatus{State: "idle", UpdatedAt: t.CreatedMS}
	}
	for _, candidate := range []string{custom, t.Name, t.Labels["herdr.session_title"], title, t.Labels["where"], v.Cmd + " (" + t.Address + ")"} {
		if v.Name = cleanStatusMessage(candidate); v.Name != "" {
			break
		}
	}
	return v
}

func (m *manager) updateLocked(t coreTerminal, broadcast bool) *liveSession {
	if s := m.sessions[t.Address]; s != nil && s.term.cwd() == t.cwd() {
		return m.updateWorkspaceLocked(t, s.view.Workspace, broadcast)
	}
	home, _ := os.UserHomeDir()
	key, _ := resolveWorkspaceKey(t.cwd(), home)
	return m.updateWorkspaceLocked(t, key, broadcast)
}

func (m *manager) updateWorkspaceLocked(t coreTerminal, key string, broadcast bool) *liveSession {
	id := t.Address
	s := m.sessions[id]
	first := s == nil
	if first {
		s = &liveSession{}
		m.sessions[id] = s
	}
	v := projectTerminal(t, m.names[id])
	v.Workspace = key
	v.StatusSeq = s.view.StatusSeq
	v.Attached = s.view.Attached
	if !first {
		v.LastActive = s.view.LastActive
		if t.Status != nil && v.LastActive.Before(time.UnixMilli(t.StatusMS)) {
			previous := s.term
			entered := previous.Status == nil || previous.Status.State != t.Status.State
			newTurn := t.Turn > previous.Turn
			switch t.Status.State {
			case "working":
				if entered || newTurn {
					v.LastActive = time.UnixMilli(t.StatusMS).UTC()
				}
			case "done", "blocked", "error":
				if entered || newTurn || t.StatusMS > previous.StatusMS {
					v.LastActive = time.UnixMilli(t.StatusMS).UTC()
				}
			}
		}
	}
	titleChanged := s.term.Title != t.Title
	s.term = t
	if titleChanged || !reflect.DeepEqual(v, s.view) {
		m.version++
		v.StatusSeq = m.version
		s.view = v
		if broadcast {
			m.broadcastEvent(sessionEvent{Type: "status", ID: id, eventStatus: &v.eventStatus})
		}
	}
	return s
}
