package graceful

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func silentConfig(timeout time.Duration) Config {
	return Config{
		ShutdownTimeout: timeout,
		Logf:            func(string, ...any) {}, // 测试期间静默日志
	}
}

func TestShutdown_StageOrderAndLIFOResources(t *testing.T) {
	mgr := NewManager(silentConfig(2 * time.Second))

	var mu sync.Mutex
	var order []string
	record := func(step string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, step)
	}

	// 故意打乱注册顺序：先注册资源（logger -> db），再注册入口，再注册 worker
	mgr.AddCloser("logger", closerFunc(func() error { record("resource:logger"); return nil }))
	mgr.AddCloser("db", closerFunc(func() error { record("resource:db"); return nil }))
	mgr.AddServer("http", serverFunc(func(ctx context.Context) error { record("ingress:http"); return nil }))
	mgr.AddWorker("mq", func(ctx context.Context) error { record("worker:mq"); return nil })

	if err := mgr.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() failed: %v", err)
	}

	// 期望顺序：Ingress -> Worker -> Resource(逆序 LIFO: db 先于 logger 关闭)
	want := []string{"ingress:http", "worker:mq", "resource:db", "resource:logger"}
	if !reflect.DeepEqual(order, want) {
		t.Errorf("shutdown order = %v, want %v", order, want)
	}

	// 重复调用 Shutdown 必须幂等且不重复执行钩子
	if err := mgr.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown() failed: %v", err)
	}
	if len(order) != len(want) {
		t.Errorf("hooks executed again on second Shutdown: %v", order)
	}
}

func TestShutdown_ParallelWithinSameStage(t *testing.T) {
	mgr := NewManager(silentConfig(2 * time.Second))

	for i := 0; i < 3; i++ {
		mgr.AddWorker("worker", func(ctx context.Context) error {
			time.Sleep(60 * time.Millisecond)
			return nil
		})
	}

	start := time.Now()
	if err := mgr.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() failed: %v", err)
	}
	elapsed := time.Since(start)

	// 3 个各耗时 60ms 的同阶段任务如果串行需要 180ms+，并发应 < 140ms
	if elapsed > 140*time.Millisecond {
		t.Errorf("expected parallel execution within stage, took %v", elapsed)
	}
}

func TestShutdown_PanicAndErrorIsolation(t *testing.T) {
	mgr := NewManager(silentConfig(2 * time.Second))

	var resourceClosed atomic.Bool
	mgr.AddServer("panicky-http", serverFunc(func(ctx context.Context) error {
		panic("unexpected nil pointer")
	}))
	mgr.AddWorker("failing-worker", func(ctx context.Context) error {
		return errors.New("flush failed")
	})
	mgr.AddCloser("critical-db", closerFunc(func() error {
		resourceClosed.Store(true)
		return nil
	}))

	err := mgr.Shutdown(context.Background())
	if err == nil {
		t.Fatalf("expected aggregated error, got nil")
	}
	if !strings.Contains(err.Error(), "panicked") || !strings.Contains(err.Error(), "flush failed") {
		t.Errorf("unexpected error message: %v", err)
	}
	if !resourceClosed.Load() {
		t.Errorf("expected critical-db resource to still be closed despite earlier panic/error")
	}
}

func TestShutdown_RealHTTPDrainsInFlightRequest(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}

	inFlightStarted := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		close(inFlightStarted)
		time.Sleep(100 * time.Millisecond) // 模拟耗时业务处理
		_, _ = w.Write([]byte("finished-ok"))
	})

	srv := &http.Server{Handler: mux}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
	}()

	mgr := NewManager(silentConfig(2 * time.Second))
	mgr.AddServer("http", srv)

	// 发起一个在途慢请求
	type respResult struct {
		body string
		err  error
	}
	respCh := make(chan respResult, 1)
	client := &http.Client{Timeout: 2 * time.Second}
	go func() {
		resp, err := client.Get("http://" + ln.Addr().String() + "/slow")
		if err != nil {
			respCh <- respResult{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		respCh <- respResult{body: string(b), err: err}
	}()

	// 确保请求已经进到 Handler 内部，再触发优雅停机
	<-inFlightStarted

	shutdownStart := time.Now()
	if err := mgr.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() failed: %v", err)
	}
	shutdownElapsed := time.Since(shutdownStart)

	// 1. 停机必须等在途请求处理完（>= 80ms）
	if shutdownElapsed < 70*time.Millisecond {
		t.Errorf("Shutdown returned too fast (%v), may not have waited for in-flight request", shutdownElapsed)
	}

	// 2. 在途请求必须完整拿到响应结果
	res := <-respCh
	if res.err != nil || res.body != "finished-ok" {
		t.Errorf("in-flight HTTP request failed: body=%q, err=%v", res.body, res.err)
	}

	// 3. 停机后新请求应被拒绝，Serve 应返回 http.ErrServerClosed
	if _, err := client.Get("http://" + ln.Addr().String() + "/slow"); err == nil {
		t.Errorf("expected new request after Shutdown to fail")
	}
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Serve() err = %v, want http.ErrServerClosed", err)
	}
}

func TestRunWithSignals_GracefulTimeoutAndForceExit(t *testing.T) {
	t.Run("first signal triggers clean shutdown", func(t *testing.T) {
		mgr := NewManager(silentConfig(time.Second))
		var cleaned atomic.Bool
		mgr.AddCloser("res", closerFunc(func() error {
			cleaned.Store(true)
			return nil
		}))

		sigCh := make(chan os.Signal, 2)
		runDone := make(chan error, 1)
		go func() {
			runDone <- mgr.runWithSignals(context.Background(), sigCh, func(ctx context.Context) error {
				<-ctx.Done()
				return nil
			})
		}()

		sigCh <- os.Interrupt
		if err := <-runDone; err != nil {
			t.Fatalf("runWithSignals() err = %v, want nil", err)
		}
		if !cleaned.Load() {
			t.Errorf("expected cleanup hook to run")
		}
	})

	t.Run("second signal forces immediate exit", func(t *testing.T) {
		mgr := NewManager(silentConfig(3 * time.Second))
		hookStarted := make(chan struct{})
		releaseHook := make(chan struct{})
		t.Cleanup(func() { close(releaseHook) })

		mgr.AddWorker("stuck-worker", func(ctx context.Context) error {
			close(hookStarted)
			select {
			case <-releaseHook:
			case <-ctx.Done():
			}
			return nil
		})

		sigCh := make(chan os.Signal, 2)
		runDone := make(chan error, 1)
		go func() {
			runDone <- mgr.runWithSignals(context.Background(), sigCh, nil)
		}()

		// 1. 第一次信号开始停机并卡在 stuck-worker
		sigCh <- os.Interrupt
		<-hookStarted

		// 2. 第二次信号强退
		start := time.Now()
		sigCh <- os.Interrupt
		err := <-runDone
		if !errors.Is(err, ErrForceShutdown) {
			t.Errorf("err = %v, want ErrForceShutdown", err)
		}
		if time.Since(start) > 300*time.Millisecond {
			t.Errorf("second signal took too long to force exit")
		}
	})

	t.Run("shutdown timeout returns ErrShutdownTimeout", func(t *testing.T) {
		mgr := NewManager(silentConfig(50 * time.Millisecond))
		releaseHook := make(chan struct{})
		t.Cleanup(func() { close(releaseHook) })

		mgr.AddWorker("slow-worker", func(ctx context.Context) error {
			select {
			case <-releaseHook:
			case <-ctx.Done():
			}
			return nil
		})

		sigCh := make(chan os.Signal, 2)
		runDone := make(chan error, 1)
		go func() {
			runDone <- mgr.runWithSignals(context.Background(), sigCh, nil)
		}()

		sigCh <- os.Interrupt
		err := <-runDone
		if !errors.Is(err, ErrShutdownTimeout) {
			t.Errorf("err = %v, want ErrShutdownTimeout", err)
		}
	})

	t.Run("startFn error triggers cleanup and returns combined error", func(t *testing.T) {
		mgr := NewManager(silentConfig(time.Second))
		var cleaned atomic.Bool
		mgr.AddCloser("res", closerFunc(func() error {
			cleaned.Store(true)
			return nil
		}))

		errBind := errors.New("bind: address already in use")
		sigCh := make(chan os.Signal, 2)
		err := mgr.runWithSignals(context.Background(), sigCh, func(ctx context.Context) error {
			return errBind
		})
		if !errors.Is(err, errBind) {
			t.Errorf("err = %v, want wrapping %v", err, errBind)
		}
		if !cleaned.Load() {
			t.Errorf("expected cleanup hook to run even when startFn fails")
		}
	})
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

type serverFunc func(ctx context.Context) error

func (f serverFunc) Shutdown(ctx context.Context) error { return f(ctx) }
