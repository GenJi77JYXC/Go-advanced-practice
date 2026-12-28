// Command gateway starts the reverse-proxy gateway.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/05-graceful-shutdown/pkg/graceful"
	"github.com/GenJi77JYXC/Go-advanced-practice/06-reverse-proxy/internal/proxy"
)

func main() {
	addr := flag.String("addr", ":8080", "gateway listen address")
	backendsExpr := flag.String("backends", "", "comma-separated backends, e.g. http://127.0.0.1:9001=3,http://127.0.0.1:9002=1")
	strategy := flag.String("strategy", "weighted", "load balance strategy: round_robin | weighted")
	healthPath := flag.String("health-path", "/healthz", "health check path")
	healthInterval := flag.Duration("health-interval", 2*time.Second, "health check interval (0 to disable)")
	demo := flag.Bool("demo", false, "start 3 local demo backends (5:1:1) for quick testing")
	flag.Parse()

	mgr := graceful.NewManager(graceful.Config{
		ShutdownTimeout: 10 * time.Second,
	})

	var backendCfgs []proxy.BackendConfig
	if *demo {
		backendCfgs = startDemoBackends(mgr)
	} else {
		if strings.TrimSpace(*backendsExpr) == "" {
			fmt.Fprintln(os.Stderr, "Error: -backends is required (or pass -demo to try local demo backends)")
			flag.Usage()
			os.Exit(1)
		}
		var err error
		backendCfgs, err = parseBackendFlags(*backendsExpr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error parsing -backends: %v\n", err)
			os.Exit(1)
		}
	}

	backends, err := proxy.ParseBackends(backendCfgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Invalid backends: %v\n", err)
		os.Exit(1)
	}

	cfg := proxy.Config{
		Backends:         backendCfgs,
		Strategy:         proxy.LBStrategy(*strategy),
		HealthPath:       *healthPath,
		HealthInterval:   *healthInterval,
		HealthTimeout:    time.Second,
		FailThreshold:    2,
		RecoverThreshold: 2,
		MaxRetries:       2,
	}

	lb := proxy.NewBalancer(backends, cfg.Strategy)
	gw := proxy.NewGateway(lb, cfg)
	hc := proxy.NewHealthChecker(lb, cfg)

	// 1. 启动主动健康检查协程，并注册到 StageWorker 阶段优雅停止
	hcCtx, hcCancel := context.WithCancel(context.Background())
	hcDone := make(chan struct{})
	go func() {
		defer close(hcDone)
		hc.Run(hcCtx)
	}()
	mgr.AddWorker("health-checker", func(ctx context.Context) error {
		hcCancel()
		select {
		case <-hcDone:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	// 2. 注册代理连接池空闲连接清理到 StageResource
	mgr.AddCloser("proxy-idle-conns", closerFunc(func() error {
		gw.CloseIdleConnections()
		return nil
	}))

	// 3. 启动网关 HTTP 服务，注册到 StageIngress（停机时最先排空在途请求）
	httpSrv := &http.Server{
		Addr:    *addr,
		Handler: gw,
	}
	mgr.AddServer("gateway-http", httpSrv)

	log.Printf("[gateway] listening on %s (strategy=%s, backends=%d)", *addr, cfg.Strategy, len(backends))
	if err := mgr.Run(context.Background(), func(ctx context.Context) error {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}); err != nil {
		log.Fatalf("gateway exited with error: %v", err)
	}
	log.Println("[gateway] exited cleanly.")
}

func parseBackendFlags(expr string) ([]proxy.BackendConfig, error) {
	items := strings.Split(expr, ",")
	out := make([]proxy.BackendConfig, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		weight := 1
		rawURL := item
		if idx := strings.LastIndex(item, "="); idx != -1 {
			w, err := strconv.Atoi(strings.TrimSpace(item[idx+1:]))
			if err != nil {
				return nil, fmt.Errorf("invalid weight in %q: %w", item, err)
			}
			weight = w
			rawURL = strings.TrimSpace(item[:idx])
		}
		out = append(out, proxy.BackendConfig{RawURL: rawURL, Weight: weight})
	}
	return out, nil
}

// startDemoBackends 启动 3 台权重为 5:1:1 的本地测试后端（注册在 StageWorker 确保网关先停它们后停）
func startDemoBackends(mgr *graceful.Manager) []proxy.BackendConfig {
	weights := []int{5, 1, 1}
	cfgs := make([]proxy.BackendConfig, 0, len(weights))

	for i, w := range weights {
		name := fmt.Sprintf("backend-%d(w=%d)", i+1, w)
		var healthy atomic.Bool
		healthy.Store(true)

		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			if !healthy.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("unhealthy"))
				return
			}
			_, _ = w.Write([]byte("ok"))
		})
		mux.HandleFunc("/toggle", func(w http.ResponseWriter, r *http.Request) {
			nowHealthy := !healthy.Load()
			healthy.Store(nowHealthy)
			log.Printf("[demo] %s health toggled -> %v", name, nowHealthy)
			_, _ = fmt.Fprintf(w, "%s healthy=%v\n", name, nowHealthy)
		})
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, "handled by %s | path=%s | XFF=%s\n",
				name, r.URL.Path, r.Header.Get("X-Forwarded-For"))
		})

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			log.Fatalf("listen demo backend failed: %v", err)
		}
		srv := &http.Server{Handler: mux}
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("demo %s error: %v", name, err)
			}
		}()

		// 挂在 StageWorker，确保先停完 gateway-http 再关模拟后端
		mgr.AddWorker("demo-"+name, srv.Shutdown)

		addr := "http://" + ln.Addr().String()
		log.Printf("[demo] started %s at %s (toggle health: %s/toggle)", name, addr, addr)
		cfgs = append(cfgs, proxy.BackendConfig{RawURL: addr, Weight: w})
	}
	return cfgs
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }
