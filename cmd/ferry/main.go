// Ferry 个人登录态同步工具。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/lonelyman0108/ferry/internal/buildinfo"
	"github.com/lonelyman0108/ferry/internal/config"
	"github.com/lonelyman0108/ferry/internal/ghnet"
	"github.com/lonelyman0108/ferry/internal/server"
	"github.com/lonelyman0108/ferry/internal/store"
)

const usage = `用法：
  ferry serve [-config ferry.yaml] [-addr 地址]   启动服务
  ferry source check [--hub] <文件或目录…>        检查来源定义与安全规则
  ferry hub index [--check] [仓库目录]            生成或校验仓库 index.json
  ferry healthcheck [-config ferry.yaml]          检查本机服务是否在线（容器健康检查用）
  ferry version               输出构建信息`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		if err := serve(os.Args[2:]); err != nil {
			slog.Error("服务退出", "err", err)
			os.Exit(1)
		}
	case "source":
		if err := runSource(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "hub":
		if err := runHub(os.Args[2:]); err != nil {
			os.Exit(1)
		}
	case "version":
		fmt.Println(buildinfo.String())
	case "healthcheck":
		if err := healthcheck(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", envOr("FERRY_CONFIG", "ferry.yaml"), "配置文件路径，也可通过 FERRY_CONFIG 指定")
	addr := fs.String("addr", "", "监听地址，覆盖配置文件中的 listen")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	var st *store.Store
	switch {
	case errors.Is(err, config.ErrNotInitialized):
	case err != nil:
		return err
	default:
		if st, err = store.Open(cfg.Database); err != nil {
			return err
		}
		defer st.Close()
		if err := st.Migrate(); err != nil {
			return fmt.Errorf("迁移数据库失败：%w", err)
		}
		slog.Info("数据库就绪", "driver", cfg.Database.Driver)
	}
	if *addr == "" {
		*addr = cfg.Listen
	}

	app, err := server.New(server.Options{ConfigPath: *cfgPath, Config: cfg, Store: st, Listen: *addr})
	if err != nil {
		return err
	}
	defer app.Close()
	if token := app.SetupToken(); token != "" {
		slog.Warn("尚未初始化：请打开管理界面完成初始化向导，需使用以下初始化令牌（每次启动时重新生成）",
			"config", *cfgPath, "setup_token", token)
	}

	srv := &http.Server{Addr: *addr, Handler: app.Handler(), ReadHeaderTimeout: 10 * time.Second}
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	workerCtx, cancelWorkers := context.WithCancel(context.Background())
	var workerWG sync.WaitGroup
	workerWG.Add(1)
	go func() {
		defer workerWG.Done()
		app.RunWorkers(workerCtx)
	}()

	stopWorkers := func(waitCtx context.Context) {
		cancelWorkers()
		done := make(chan struct{})
		go func() {
			workerWG.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-waitCtx.Done():
			slog.Warn("等待后台任务退出超时", "err", waitCtx.Err())
		}
		if waiter, ok := any(app).(interface{ Wait(context.Context) error }); ok {
			if err := waiter.Wait(waitCtx); err != nil {
				slog.Warn("等待在途通知退出超时", "err", err)
			}
		}
		ghnet.CloseIdle()
	}

	errc := make(chan error, 1)
	go func() {
		slog.Info("开始监听", "addr", *addr, "version", buildinfo.Version)
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		stopWorkers(waitCtx)
		return err
	case <-sigCtx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	shutdownErr := srv.Shutdown(shutdownCtx)
	stopWorkers(shutdownCtx)
	if shutdownErr != nil && !errors.Is(shutdownErr, http.ErrServerClosed) {
		return shutdownErr
	}
	return nil
}

// healthcheck 请求本机的 /healthz。监听地址按和 serve 相同的规则读配置；没写主机或写的是 0.0.0.0、[::]
// 时改问 127.0.0.1。精简镜像里没有 curl，容器健康检查靠它。
func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	cfgPath := fs.String("config", envOr("FERRY_CONFIG", "ferry.yaml"), "配置文件路径")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil && !errors.Is(err, config.ErrNotInitialized) {
		return err
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return fmt.Errorf("监听地址 %q 无效：%w", cfg.Listen, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/healthz 返回 %s", resp.Status)
	}
	return nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
