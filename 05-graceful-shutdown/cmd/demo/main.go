// Command demo demonstrates graceful shutdown of application resources.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/05-graceful-shutdown/pkg/graceful"
)

type mockCloser struct {
	name  string
	delay time.Duration
}

func (m mockCloser) Close() error {
	time.Sleep(m.delay)
	log.Printf("[%s] closed cleanly", m.name)
	return nil
}

func main() {
	mgr := graceful.NewManager(graceful.Config{
		ShutdownTimeout: 10 * time.Second,
	})

	// 1. 按初始化顺序注册底层资源（停机时将按 LIFO 逆序关闭：先关 db-pool，最后刷盘 logger）
	mgr.AddCloser("logger", mockCloser{name: "logger", delay: 100 * time.Millisecond})
	mgr.AddCloser("db-pool", mockCloser{name: "db-pool", delay: 150 * time.Millisecond})

	// 2. 启动一个模拟的后台消费 Worker，并向管理器注册它的停止钩子
	workerStop := make(chan struct{})
	var workerWg sync.WaitGroup
	workerWg.Add(1)
	go func() {
		defer workerWg.Done()
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				log.Println("[mq-worker] processed a background job")
			case <-workerStop:
				log.Println("[mq-worker] draining current job (500ms)...")
				time.Sleep(500 * time.Millisecond)
				log.Println("[mq-worker] exited cleanly")
				return
			}
		}
	}()
	mgr.AddWorker("mq-worker", func(ctx context.Context) error {
		close(workerStop)
		done := make(chan struct{})
		go func() {
			workerWg.Wait()
			close(done)
		}()
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	// 3. 配置 HTTP Server，提供一个 4 秒慢接口用于实测在途请求保护
	mux := http.NewServeMux()
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "pong")
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		log.Println("[http] /slow request accepted, processing for 4s...")
		time.Sleep(4 * time.Second)
		log.Println("[http] /slow request completed!")
		_, _ = fmt.Fprintln(w, "slow request finished safely!")
	})

	srv := &http.Server{
		Addr:    ":8080",
		Handler: mux,
	}
	mgr.AddServer("http-server", srv)

	// 4. 阻塞运行，等待 Ctrl+C 或异常退出
	log.Println("Server listening on :8080 (try: curl http://127.0.0.1:8080/slow, then press Ctrl+C)")
	err := mgr.Run(context.Background(), func(ctx context.Context) error {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})
	if err != nil {
		log.Printf("Exited with error: %v", err)
		os.Exit(1)
	}
	log.Println("Application exited cleanly (code 0).")
}
