package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

// version 是构建时写入的版本（提交号），见 deploy/install.sh；开发构建为 dev。
var version = "dev"

func limpetHome() (string, error) {
	if h := os.Getenv("LIMPET_HOME"); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".limpet"), nil
}

func main() {
	args := os.Args[1:]
	if len(args) >= 1 && args[0] == "version" {
		fmt.Println(version)
		return
	}
	if len(args) > 0 {
		log.Fatal("未知参数")
	}
	if err := runServer(); err != nil {
		log.Fatal(err)
	}
}

func runServer() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	addr := os.Getenv("LIMPET_ADDR")
	if addr == "" {
		addr = "127.0.0.1:4040"
	}
	base, err := limpetHome()
	if err != nil {
		return err
	}
	releaseLock, err := lockServer(base)
	if err != nil {
		return err
	}
	m, err := newManager()
	if err != nil {
		return errors.Join(fmt.Errorf("初始化失败: %w", err), releaseLock())
	}

	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	go m.cleanUploadsPeriodically(watchCtx)
	watchDone := make(chan struct{})
	go func() { defer close(watchDone); supervise(watchCtx, m.socket, m) }()
	srv := &http.Server{Addr: addr, Handler: m.handler()}
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.ListenAndServe() }()
	log.Printf("limpet-server %s 监听 %s", version, addr)
	var serveErr error
	select {
	case <-ctx.Done():
		log.Printf("server 停止")
	case err := <-serveDone:
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = err
		}
	}

	cancelWatch()

	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelDrain()
	if !drainServer(drainCtx, srv, watchDone) {
		// The OS releases the directory lock with the remaining connections.
		return serveErr
	}
	return errors.Join(serveErr, m.close(), releaseLock())
}

func drainServer(ctx context.Context, srv *http.Server, watchDone <-chan struct{}) bool {
	err := srv.Shutdown(ctx)
	if err == nil {
		select {
		case <-watchDone:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	if err != nil {
		log.Printf("停服未排空 DB 使用者，保留 SQLite 连接至进程退出: %v", errors.Join(err, srv.Close()))
		return false
	}
	return true
}

func (m *manager) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/settings", m.handleGetSettings)
	mux.HandleFunc("PUT /api/settings", m.handlePutSettings)
	mux.HandleFunc("GET /api/order", m.handleGetOrder)
	mux.HandleFunc("PUT /api/order", m.handlePutOrder)
	mux.HandleFunc("GET /api/templates", m.handleTemplates)
	mux.HandleFunc("POST /api/term/{id}/seen", m.handleSeen)
	mux.HandleFunc("POST /api/term", m.handleCreate)
	mux.HandleFunc("POST /api/uploads", m.handleUpload)
	mux.HandleFunc("GET /api/term", m.handleList)
	mux.HandleFunc("GET /api/term/{id}/project", m.handleProject)
	mux.HandleFunc("GET /api/term/{id}/files", m.handleProjectFiles)
	mux.HandleFunc("GET /api/term/{id}/file", m.handleProjectFile)
	mux.HandleFunc("GET /api/term/{id}/file/raw", m.handleProjectRaw)
	mux.HandleFunc("GET /api/term/{id}/resolve", m.handleProjectResolve)
	mux.HandleFunc("GET /api/term/{id}/git/status", m.handleProjectGitStatus)
	mux.HandleFunc("GET /api/term/{id}/git/commits", m.handleProjectCommits)
	mux.HandleFunc("GET /api/term/{id}/git/commit/{hash}", m.handleProjectCommit)
	mux.HandleFunc("GET /api/term/{id}/git/diff", m.handleProjectDiff)
	mux.HandleFunc("GET /api/workspaces", m.handleWorkspaces)
	mux.HandleFunc("GET /api/workspaces/open", m.handleOpenWorkspaces)
	mux.HandleFunc("POST /api/workspaces/close", m.handleCloseWorkspace)
	mux.HandleFunc("GET /api/dirs", m.handleListDirs)
	mux.HandleFunc("POST /api/dirs", m.handleCreateDir)
	mux.HandleFunc("POST /api/term/{id}/close", m.handleClose)
	mux.HandleFunc("POST /api/term/{id}/rename", m.handleRename)
	mux.HandleFunc("GET /api/ws/term/{id}", m.handleWS)
	mux.HandleFunc("GET /api/ws/events", m.handleEvents)

	// 未知 API 路由统一 404 JSON，不静默落进静态文件。
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "接口不存在"})
	})

	// 前端页面：发布二进制内嵌；开发构建退回磁盘上的 web/dist；都没有则只有 API。
	if pages := pageHandler(); pages != nil {
		mux.Handle("/", pages)
	}

	return http.NewCrossOriginProtection().Handler(mux)
}

func lockServer(base string) (func() error, error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(filepath.Join(base, "server.lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("无法独占 Limpet 数据目录 %s: %w", base, err)
	}
	return func() error { return syscall.Close(fd) }, nil
}
