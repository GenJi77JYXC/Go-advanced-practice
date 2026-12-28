package proxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/05-graceful-shutdown/pkg/graceful"
)

func waitCond(t *testing.T, timeout time.Duration, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for: %s", msg)
}

func TestGateway_HeaderCleaningXFFAndRedirect(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}

		// 验证 Hop-by-hop 头已被剥离
		if r.Header.Get("X-Secret-Hop") != "" || r.Header.Get("Keep-Alive") != "" {
			t.Errorf("hop-by-hop headers leaked to backend: %+v", r.Header)
		}
		// 验证业务头和 X-Forwarded-* 头正确保留与追加
		if r.Header.Get("X-Custom") != "ok" {
			t.Errorf("missing X-Custom header")
		}
		if xff := r.Header.Get("X-Forwarded-For"); !strings.HasPrefix(xff, "10.0.0.1, ") {
			t.Errorf("unexpected X-Forwarded-For: %q", xff)
		}
		if r.Header.Get("X-Forwarded-Proto") != "http" {
			t.Errorf("unexpected X-Forwarded-Proto: %q", r.Header.Get("X-Forwarded-Proto"))
		}

		// 后端故意返回自定义逐跳头，验证网关会替客户端剥掉它
		w.Header().Set("Connection", "X-Resp-Hop")
		w.Header().Set("X-Resp-Hop", "should-be-stripped")
		w.Header().Set("X-Backend", "v1")
		_, _ = w.Write([]byte("hello:" + r.URL.Path + "?" + r.URL.RawQuery))
	}))
	t.Cleanup(backend.Close)

	backends, err := ParseBackends([]BackendConfig{{RawURL: backend.URL}})
	if err != nil {
		t.Fatalf("ParseBackends failed: %v", err)
	}
	gw := NewGateway(NewBalancer(backends, StrategyRoundRobin), Config{
		Logf: func(string, ...any) {},
	})
	defer gw.CloseIdleConnections()

	proxySrv := httptest.NewServer(gw)
	t.Cleanup(proxySrv.Close)

	// 禁止测试 Client 自动跟随重定向，验证网关原样透传 302
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. 测试头清洗、XFF 和路径参数转发
	req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/api/users?id=42", nil)
	req.Header.Set("Connection", "X-Secret-Hop")
	req.Header.Set("X-Secret-Hop", "drop-me")
	req.Header.Set("Keep-Alive", "timeout=5")
	req.Header.Set("X-Custom", "ok")
	req.Header.Set("X-Forwarded-For", "10.0.0.1")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("proxy request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.Header.Get("X-Resp-Hop") != "" {
		t.Errorf("response hop-by-hop header leaked to client")
	}
	if resp.Header.Get("X-Backend") != "v1" || string(body) != "hello:/api/users?id=42" {
		t.Errorf("unexpected response: header=%q body=%q", resp.Header.Get("X-Backend"), body)
	}

	// 2. 测试 302 重定向透传
	redirResp, err := client.Get(proxySrv.URL + "/redirect")
	if err != nil {
		t.Fatalf("redirect request failed: %v", err)
	}
	_ = redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusFound || redirResp.Header.Get("Location") != "/login" {
		t.Errorf("expected 302 -> /login, got %d -> %q", redirResp.StatusCode, redirResp.Header.Get("Location"))
	}
}

func TestGateway_FailoverWhenBackendCrashes(t *testing.T) {
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := deadSrv.URL
	deadSrv.Close() // 模拟节点1突然崩溃，但健康检查还没来得及摘除它

	aliveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("from-alive"))
	}))
	t.Cleanup(aliveSrv.Close)

	backends, _ := ParseBackends([]BackendConfig{
		{RawURL: deadURL},
		{RawURL: aliveSrv.URL},
	})
	gw := NewGateway(NewBalancer(backends, StrategyRoundRobin), Config{
		MaxRetries: 1,
		Logf:       func(string, ...any) {},
	})
	defer gw.CloseIdleConnections()

	proxySrv := httptest.NewServer(gw)
	t.Cleanup(proxySrv.Close)

	// 连续发 4 次请求：即使轮询撞上 deadSrv，也应该自动故障转移到 aliveSrv 全部成功
	for i := 0; i < 4; i++ {
		resp, err := http.Get(proxySrv.URL + "/ping")
		if err != nil {
			t.Fatalf("request %d failed: %v", i, err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(b) != "from-alive" {
			t.Fatalf("request %d got (%d, %q), want (200, from-alive)", i, resp.StatusCode, b)
		}
	}
}

func TestHealthChecker_EvictAndRecover(t *testing.T) {
	var b1Healthy atomic.Bool
	b1Healthy.Store(true)

	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			if !b1Healthy.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write([]byte("b1"))
	}))
	t.Cleanup(srv1.Close)

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write([]byte("b2"))
	}))
	t.Cleanup(srv2.Close)

	backends, _ := ParseBackends([]BackendConfig{
		{RawURL: srv1.URL},
		{RawURL: srv2.URL},
	})
	lb := NewBalancer(backends, StrategyRoundRobin)
	cfg := Config{
		HealthPath:       "/healthz",
		HealthInterval:   20 * time.Millisecond,
		HealthTimeout:    200 * time.Millisecond,
		FailThreshold:    2,
		RecoverThreshold: 2,
		Logf:             func(string, ...any) {},
	}
	cfg.normalize()
	hc := NewHealthChecker(lb, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	hcDone := make(chan struct{})
	go func() {
		defer close(hcDone)
		hc.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-hcDone
	})

	// 1. 让节点 1 健康检查连续失败 -> 应被自动摘除
	b1Healthy.Store(false)
	waitCond(t, time.Second, func() bool {
		return !backends[0].IsAlive()
	}, "backend 1 to be marked DOWN")

	// 此时调度只会选中节点 2
	for i := 0; i < 4; i++ {
		if got := lb.Next(nil); got != backends[1] {
			t.Fatalf("expected only backend 2 while b1 is down, got %s", got.URL)
		}
	}

	// 2. 恢复节点 1 -> 连续健康检查成功后应自动重新上线
	b1Healthy.Store(true)
	waitCond(t, time.Second, func() bool {
		return backends[0].IsAlive()
	}, "backend 1 to recover UP")
}

func TestGateway_WithGracefulShutdown(t *testing.T) {
	started := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(80 * time.Millisecond)
		_, _ = w.Write([]byte("drained-ok"))
	}))
	t.Cleanup(backend.Close)

	backends, _ := ParseBackends([]BackendConfig{{RawURL: backend.URL}})
	gw := NewGateway(NewBalancer(backends, StrategyRoundRobin), Config{
		Logf: func(string, ...any) {},
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	httpSrv := &http.Server{Handler: gw}
	go func() { _ = httpSrv.Serve(ln) }()

	// 使用第 5 站写的 pkg/graceful 托管网关停机生命周期
	mgr := graceful.NewManager(graceful.Config{
		ShutdownTimeout: 2 * time.Second,
		Logf:            func(string, ...any) {},
	})
	mgr.AddCloser("proxy-idle-conns", closerFunc(func() error {
		gw.CloseIdleConnections()
		return nil
	}))
	mgr.AddServer("gateway-http", httpSrv)

	respCh := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/slow")
		if err != nil {
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		respCh <- string(b)
	}()

	<-started
	if err := mgr.Shutdown(context.Background()); err != nil {
		t.Fatalf("graceful Shutdown failed: %v", err)
	}

	if got := <-respCh; got != "drained-ok" {
		t.Errorf("in-flight proxied response = %q, want drained-ok", got)
	}
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }
