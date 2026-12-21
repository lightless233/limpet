package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const uploadLimit = 10 << 20

var uploadExtensions = map[string]string{
	"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif",
}

func (m *manager) handleUpload(w http.ResponseWriter, r *http.Request) {
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, uploadLimit))
	header, err := body.Peek(512)
	if err != nil && err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "读取图片失败"})
		return
	}
	if len(header) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "图片不能为空"})
		return
	}

	ext := uploadExtensions[http.DetectContentType(header)]
	var path string
	if ext == "" {
		// 无 Content-Length 的请求也优先报告超限。
		_, err = io.Copy(io.Discard, body)
	} else {
		path, err = m.saveUpload(body, ext)
	}
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "单张图片不能超过 10 MiB"})
	} else if err != nil {
		log.Printf("上传图片失败: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "上传图片失败"})
	} else if ext == "" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "仅支持 PNG、JPEG、WebP 和 GIF 图片"})
	} else {
		writeJSON(w, http.StatusOK, map[string]string{"path": path})
	}
}

func (m *manager) saveUpload(body io.Reader, ext string) (string, error) {
	if err := os.MkdirAll(m.uploadDir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(m.uploadDir, ".limpet-upload-*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, body)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	path := filepath.Join(m.uploadDir, "limpet-"+time.Now().Format("20060102-150405")+"-"+newID()+ext)
	return path, os.Rename(tmp.Name(), path)
}

var uploadName = regexp.MustCompile(`^(limpet-[0-9]{8}-[0-9]{6}-[0-9a-f]{16}\.(png|jpg|webp|gif)|\.limpet-upload-[0-9]+\.tmp)$`)

func (m *manager) cleanUploadsPeriodically(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		m.cleanUploads(time.Now().Add(-7 * 24 * time.Hour))
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *manager) cleanUploads(cutoff time.Time) {
	entries, err := os.ReadDir(m.uploadDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("读取图片上传目录失败: %v", err)
		}
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !uploadName.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
			err = os.Remove(filepath.Join(m.uploadDir, entry.Name()))
		}
		if err != nil {
			log.Printf("清理上传图片 %s 失败: %v", entry.Name(), err)
		}
	}
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
