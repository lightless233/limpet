package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func TestImageUpload(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("LIMPET_HOME", "dev")
	m, err := newManager(launchDirect)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	handler := m.handler()
	dir, err := filepath.Abs("dev/uploads")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("上传目录未按需创建: %v", err)
	}

	png := []byte("\x89PNG\r\n\x1a\n")
	large := make([]byte, 10*1024*1024+1)
	copy(large, png)
	for _, tc := range []struct {
		name   string
		data   []byte
		status int
		ext    string
	}{
		{"empty", nil, 400, ""},
		{"text", []byte("not a PNG"), 415, ""},
		{"svg", []byte("<svg></svg>"), 415, ""},
		{"heic", []byte("\x00\x00\x00\x18ftypheic"), 415, ""},
		{"avif", []byte("\x00\x00\x00\x18ftypavif"), 415, ""},
		{"over limit", large, 413, ""},
		{"at limit", large[:len(large)-1], 200, ".png"},
		{"jpeg", []byte("\xff\xd8\xff\xe0JFIF"), 200, ".jpg"},
		{"webp", []byte("RIFF\x12\x00\x00\x00WEBPVP8 "), 200, ".webp"},
		{"gif", []byte("GIF89a"), 200, ".gif"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/api/uploads", bytes.NewReader(tc.data))
			r.ContentLength = -1
			r.Header.Set("Content-Type", "image/png")
			r.Header.Set("Content-Disposition", `attachment; filename="../../fake.png"`)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			var result struct{ Path, Error string }
			if w.Code != tc.status || json.Unmarshal(w.Body.Bytes(), &result) != nil {
				t.Fatalf("响应 %d: %s", w.Code, w.Body)
			}
			if tc.status != http.StatusOK {
				if result.Error == "" || result.Path != "" {
					t.Fatalf("错误响应: %+v", result)
				}
			} else {
				path := result.Path
				if filepath.Dir(path) != dir || filepath.Ext(path) != tc.ext ||
					!regexp.MustCompile(`^limpet-\d{8}-\d{6}-[0-9a-f]+\.`).MatchString(filepath.Base(path)) {
					t.Fatalf("上传路径 %q", path)
				}
				for name, mode := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
					info, err := os.Stat(name)
					if err != nil || info.Mode().Perm() != mode {
						t.Fatalf("权限 %s: %v, %v", name, info, err)
					}
				}
				data, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(data, tc.data) {
					t.Fatalf("原始图片不一致: %v", err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			entries, err := os.ReadDir(dir)
			if len(entries) != 0 || (err != nil && !errors.Is(err, os.ErrNotExist)) {
				t.Fatalf("发现残留文件: %v, %v", entries, err)
			}
		})
	}
}

func TestUploadCleanup(t *testing.T) {
	dir := t.TempDir()
	m := &manager{uploadDir: dir}
	old := time.Now().Add(-8 * 24 * time.Hour)
	expired := "limpet-20261201-090000-1234567890abcdef.png"
	fresh := "limpet-20261201-090001-1234567890abcdef.jpg"
	link := "limpet-20261201-090002-1234567890abcdef.gif"
	nested := "limpet-20261201-090003-1234567890abcdef.webp"
	if err := os.Mkdir(filepath.Join(dir, nested), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(expired, filepath.Join(dir, link)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{expired, fresh, ".limpet-upload-123.tmp", "unrelated.png", filepath.Join(nested, expired)} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if name != fresh {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	m.cleanUploads(time.Now().Add(-7 * 24 * time.Hour))
	for _, name := range []string{expired, ".limpet-upload-123.tmp"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("未清理 %s: %v", name, err)
		}
	}
	for _, name := range []string{fresh, link, "unrelated.png", filepath.Join(nested, expired)} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("误删 %s: %v", name, err)
		}
	}
}
