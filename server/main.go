// Limpet server：自研会话宿主（spec 003/004/005）。单二进制两种角色：
//
//	limpet-server               —— server：路由 + 注册表 + worker 监督。前台运行或作为
//	                               systemd 用户服务运行，由 LIMPET_WORKER_LAUNCH 选择 worker 的启动方式
//	limpet-server worker <uuid> —— worker：PTY 持有进程，自成会话，独立存活；
//	                               多视图（spec 004）：PTY 输出广播给所有接入的渲染器
//
// server 停止（Ctrl+C / kill / systemctl stop / 崩溃）绝不触碰 worker——它们继续运行，
// 新 server 靠扫描 socket 目录 + 探测握手找回（spec 003「运行方式与生命周期边界」）。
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

// limpetHome 是数据根目录（会话 socket、录制、注册表）。默认 ~/.limpet，正式服务用它；
// 开发与测试用 LIMPET_HOME 指向别的目录——两个 server 不能共用一个注册表：注册表由 server
// 单写者在内存里持有，互相覆盖会丢掉对方登记的会话名。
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
	if len(args) >= 2 && args[0] == "worker" {
		base, err := limpetHome()
		if err != nil {
			log.Fatal(err)
		}
		paths := sessionPaths{
			histDir:   filepath.Join(base, "history"),
			socketDir: filepath.Join(base, "workers"),
			dbPath:    filepath.Join(base, dbFilename),
		}
		if err := runWorker(args[1], paths); err != nil {
			log.Fatal(err)
		}
		return
	}

	if filepath.Base(os.Args[0]) == "limpet" {
		code, err := runCLI(args)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
	if err := runServer(); err != nil {
		log.Fatal(err)
	}
}

func runServer() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// worker 的启动方式要先核实：systemd-run 方式下拉不起单元就不启动（见 launch.go）。
	launch, err := launchFromEnv(os.Getenv("LIMPET_WORKER_LAUNCH"))
	if err != nil {
		return err
	}
	if err := checkLaunch(launch); err != nil {
		return err
	}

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
	m, err := newManager(launch)
	if err != nil {
		return errors.Join(fmt.Errorf("初始化失败: %w", err), releaseLock())
	}

	control, err := listenControl(base)
	if err != nil {
		return errors.Join(fmt.Errorf("启动本机控制通道: %w", err), m.close(), releaseLock())
	}
	controlDone := make(chan struct{})
	go func() {
		defer close(controlDone)
		m.serveControl(control)
	}()
	m.reconcileWorkersContext(ctx)
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	go m.cleanUploadsPeriodically(watchCtx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		m.watchWorkers(watchCtx, reconcileInterval)
	}()

	srv := &http.Server{Addr: addr, Handler: m.handler()}
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.ListenAndServe() }()
	log.Printf("limpet-server %s 监听 %s", version, addr)
	var serveErr error
	select {
	case <-ctx.Done():
		log.Printf("server 停止（worker 不受影响）")
	case err := <-serveDone:
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = err
		}
	}

	cancelWatch()
	controlErr := control.Close()
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelDrain()
	if !drainServer(drainCtx, srv, controlDone, watchDone) {
		// The OS releases the directory lock with the remaining connections.
		return errors.Join(serveErr, controlErr)
	}
	return errors.Join(serveErr, controlErr, m.close(), releaseLock())
}

func drainServer(ctx context.Context, srv *http.Server, controlDone, watchDone <-chan struct{}) bool {
	err := srv.Shutdown(ctx)
	if err == nil {
		for _, done := range []<-chan struct{}{controlDone, watchDone} {
			select {
			case <-done:
			case <-ctx.Done():
				err = ctx.Err()
			}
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
