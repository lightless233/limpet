package main

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	projectTextLimit  = 1 << 20
	projectImageLimit = 10 << 20
	projectImageCSP   = "default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox"
)

var (
	errProjectOutside  = errors.New("路径指向当前项目目录之外，已禁止访问")
	errProjectFileType = errors.New("路径不是常规文件")
	projectImageTypes  = map[string]string{
		".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
		".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp",
		".avif": "image/avif", ".ico": "image/x-icon", ".svg": "image/svg+xml",
	}
	projectLanguages = map[string]string{
		".go": "go", ".js": "javascript", ".mjs": "javascript", ".cjs": "javascript",
		".jsx": "javascript", ".ts": "typescript", ".tsx": "typescript",
		".vue": "vue", ".rs": "rust", ".json": "json", ".yaml": "yaml", ".yml": "yaml",
		".toml": "toml", ".sh": "bash", ".bash": "bash", ".zsh": "bash", ".py": "python",
		".css": "css", ".html": "xml", ".xml": "xml", ".sql": "sql",
		".md": "markdown", ".mdx": "markdown", ".markdown": "markdown",
	}
)

func projectFileLanguage(name string) string {
	switch strings.ToLower(path.Base(name)) {
	case "makefile", "gnumakefile":
		return "makefile"
	case "dockerfile", "containerfile":
		return "dockerfile"
	default:
		return projectLanguages[strings.ToLower(path.Ext(name))]
	}
}

func cleanProjectPath(raw string, allowRoot bool) (string, error) {
	if strings.HasPrefix(raw, "/") || strings.ContainsAny(raw, "\x00\\") {
		return "", projectError{http.StatusBadRequest, errors.New("路径必须为项目相对路径")}
	}
	name := path.Clean(raw)
	if name == ".." || strings.HasPrefix(name, "../") || (!allowRoot && name == ".") {
		return "", projectError{http.StatusBadRequest, errors.New("项目相对路径不合法")}
	}
	return name, nil
}

func (p projectContext) diskRelative(absolute string) (string, error) {
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	rel, inside := projectRelative(p.root, resolved)
	if !inside {
		return "", errProjectOutside
	}
	if rel == "" {
		return ".", nil
	}
	return rel, nil
}

func projectDiskError(err error) error {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errProjectOutside), errors.Is(err, os.ErrPermission):
		status = http.StatusForbidden
	case errors.Is(err, syscall.ENOTDIR), errors.Is(err, errProjectFileType), errors.Is(err, syscall.ENXIO):
		status = http.StatusBadRequest
	case errors.Is(err, os.ErrNotExist):
		status = http.StatusNotFound
	}
	return projectError{status, err}
}

func (p projectContext) openRegular(root *os.Root, name string) (*os.File, os.FileInfo, error) {
	rel, err := p.diskRelative(filepath.Join(p.root, name))
	if err != nil {
		return nil, nil, projectDiskError(err)
	}
	file, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, projectDiskError(err)
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		if err == nil {
			err = errProjectFileType
		}
		return nil, nil, projectDiskError(err)
	}
	return file, info, nil
}

func (m *manager) handleProjectFiles(w http.ResponseWriter, r *http.Request) {
	p, ok := m.projectRequest(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	dir, err := cleanProjectPath(query.Get("path"), true)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	root, err := os.OpenRoot(p.root)
	if err != nil {
		writeProjectError(w, projectDiskError(err))
		return
	}
	defer root.Close()
	rel, err := p.diskRelative(filepath.Join(p.root, dir))
	if err != nil {
		writeProjectError(w, projectDiskError(err))
		return
	}
	handle, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		writeProjectError(w, projectDiskError(err))
		return
	}
	defer handle.Close()
	items, err := handle.ReadDir(-1)
	if err != nil {
		writeProjectError(w, projectDiskError(err))
		return
	}
	type entry struct {
		Name        string    `json:"name"`
		Path        string    `json:"path"`
		Kind        string    `json:"kind"`
		Size        int64     `json:"size"`
		Mtime       time.Time `json:"mtime"`
		IsSymlink   bool      `json:"isSymlink"`
		OutsideRoot bool      `json:"outsideRoot"`
		Dangling    bool      `json:"dangling"`
	}
	entries := make([]entry, 0, len(items))
	for _, item := range items {
		if r.Context().Err() != nil {
			return
		}
		name := item.Name()
		if query.Get("hidden") != "1" && strings.HasPrefix(name, ".") {
			continue
		}
		e := entry{Name: name, Path: path.Join(dir, name), Kind: "file"}
		itemPath := path.Join(rel, name)
		info, err := root.Lstat(itemPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			writeProjectError(w, projectDiskError(err))
			return
		}
		e.Size, e.Mtime = info.Size(), info.ModTime().UTC()
		e.IsSymlink = info.Mode()&os.ModeSymlink != 0
		if e.IsSymlink {
			target, targetErr := p.diskRelative(filepath.Join(p.root, itemPath))
			if targetErr == nil {
				info, targetErr = root.Stat(target)
			}
			switch {
			case errors.Is(targetErr, errProjectOutside):
				e.OutsideRoot = true
			case errors.Is(targetErr, os.ErrNotExist), errors.Is(targetErr, syscall.ELOOP), errors.Is(targetErr, syscall.ENOTDIR):
				e.Dangling = true
			case targetErr != nil:
				writeProjectError(w, projectDiskError(targetErr))
				return
			default:
				e.Size, e.Mtime = info.Size(), info.ModTime().UTC()
			}
		}
		if !e.OutsideRoot && !e.Dangling && info.IsDir() {
			e.Kind, e.Size = "dir", 0
		}
		entries = append(entries, e)
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if byKind := cmp.Compare(a.Kind, b.Kind); byKind != 0 {
			return byKind
		}
		if byName := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); byName != 0 {
			return byName
		}
		return cmp.Compare(a.Name, b.Name)
	})
	writeJSON(w, http.StatusOK, struct {
		ProjectKey string  `json:"projectKey"`
		Path       string  `json:"path"`
		Parent     string  `json:"parent"`
		Entries    []entry `json:"entries"`
	}{p.key, projectJSONPath(dir), projectJSONPath(path.Dir(dir)), entries})
}

func projectJSONPath(name string) string {
	if name == "." {
		return ""
	}
	return name
}

func (m *manager) projectFileRequest(w http.ResponseWriter, r *http.Request) (projectContext, string, *os.File, os.FileInfo) {
	p, ok := m.projectRequest(w, r)
	if !ok {
		return p, "", nil, nil
	}
	name, err := cleanProjectPath(r.URL.Query().Get("path"), false)
	if err != nil {
		writeProjectError(w, err)
		return p, "", nil, nil
	}
	root, err := os.OpenRoot(p.root)
	if err != nil {
		writeProjectError(w, projectDiskError(err))
		return p, "", nil, nil
	}
	defer root.Close()
	file, info, err := p.openRegular(root, name)
	if err != nil {
		writeProjectError(w, err)
		return p, "", nil, nil
	}
	return p, name, file, info
}

func (m *manager) handleProjectFile(w http.ResponseWriter, r *http.Request) {
	p, name, file, info := m.projectFileRequest(w, r)
	if file == nil {
		return
	}
	defer file.Close()

	query := url.Values{"root": {p.key}, "path": {name}}
	result := struct {
		ProjectKey string    `json:"projectKey"`
		Kind       string    `json:"kind"`
		Path       string    `json:"path"`
		Name       string    `json:"name"`
		Size       int64     `json:"size"`
		Mtime      time.Time `json:"mtime"`
		MIME       string    `json:"mime"`
		Language   string    `json:"language"`
		IsMarkdown bool      `json:"isMarkdown"`
		LineCount  int       `json:"lineCount"`
		Content    string    `json:"content"`
		LimitBytes int       `json:"limitBytes,omitempty"`
		RawURL     string    `json:"rawUrl"`
	}{
		ProjectKey: p.key, Path: name, Name: path.Base(name), Size: info.Size(), Mtime: info.ModTime().UTC(),
		RawURL: "/api/term/" + url.PathEscape(r.PathValue("id")) + "/file/raw?" + query.Encode(),
	}
	ext := strings.ToLower(path.Ext(name))
	result.MIME = projectImageTypes[ext]
	switch {
	case result.MIME != "":
		result.Kind = "image"
		if info.Size() > projectImageLimit {
			result.Kind, result.LimitBytes = "too_large", projectImageLimit
		}
	case info.Size() > projectTextLimit:
		result.Kind, result.LimitBytes = "too_large", projectTextLimit
		result.MIME = mime.TypeByExtension(ext)
	default:
		content, err := io.ReadAll(io.LimitReader(file, projectTextLimit+1))
		if err != nil {
			writeProjectError(w, projectDiskError(err))
			return
		}
		if len(content) > projectTextLimit {
			result.Kind, result.LimitBytes = "too_large", projectTextLimit
		} else {
			result.MIME = http.DetectContentType(content)
			if projectBinary(content, result.MIME) {
				result.Kind = "binary"
			} else {
				result.Kind, result.Content = "text", string(content)
				result.Language = projectFileLanguage(name)
				result.IsMarkdown = result.Language == "markdown"
				result.LineCount = projectLineCount(content)
			}
		}
	}
	if result.MIME == "" {
		result.MIME = "application/octet-stream"
	}
	writeJSON(w, http.StatusOK, result)
}

func projectBinary(data []byte, mimeType string) bool {
	if bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 {
		return true
	}
	if utf8.Valid(data) || strings.HasPrefix(mimeType, "text/") {
		return false
	}
	invalid := 0
	for _, r := range string(data) {
		if r == utf8.RuneError {
			invalid++
		}
	}
	return invalid*20 > len(data)
}

func projectLineCount(data []byte) int {
	count := bytes.Count(data, []byte{'\n'})
	if len(data) != 0 && data[len(data)-1] != '\n' {
		count++
	}
	return count
}

func (m *manager) handleProjectRaw(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, name, file, info := m.projectFileRequest(w, r)
	if file == nil {
		return
	}
	defer file.Close()

	mimeType := projectImageTypes[strings.ToLower(path.Ext(name))]
	if mimeType != "" && r.URL.Query().Get("download") != "1" {
		w.Header().Set("Content-Security-Policy", projectImageCSP)
	} else {
		mimeType = "application/octet-stream"
		encoded := strings.ReplaceAll(url.QueryEscape(path.Base(name)), "+", "%20")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+encoded)
	}
	w.Header().Set("Content-Type", mimeType)
	http.ServeContent(w, r, path.Base(name), info.ModTime(), file)
}

func (m *manager) handleProjectResolve(w http.ResponseWriter, r *http.Request) {
	p, ok := m.projectRequest(w, r)
	if !ok {
		return
	}
	resolved := struct {
		Exists     bool    `json:"exists"`
		ProjectKey string  `json:"projectKey"`
		Kind       string  `json:"kind,omitempty"`
		Path       *string `json:"path,omitempty"`
	}{ProjectKey: p.key}
	target := strings.TrimPrefix(r.URL.Query().Get("target"), "file://")
	if target == "" || strings.ContainsAny(target, "\x00\\") {
		writeJSON(w, http.StatusOK, resolved)
		return
	}
	root, err := os.OpenRoot(p.root)
	if err != nil {
		writeProjectError(w, projectDiskError(err))
		return
	}
	defer root.Close()

	candidates := []string{target}
	if !filepath.IsAbs(target) {
		candidates = []string{filepath.Join(p.cwd, target), filepath.Join(p.root, target)}
		if strings.HasPrefix(target, "a/") || strings.HasPrefix(target, "b/") {
			candidates = append(candidates, filepath.Join(p.root, target[2:]))
		}
	}
	for _, candidate := range candidates {
		name, err := p.diskRelative(candidate)
		if err != nil {
			continue
		}
		info, err := root.Stat(name)
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			continue
		}
		name = projectJSONPath(name)
		resolved.Exists, resolved.Path, resolved.Kind = true, &name, "file"
		if info.IsDir() {
			resolved.Kind = "dir"
		}
		break
	}
	writeJSON(w, http.StatusOK, resolved)
}
