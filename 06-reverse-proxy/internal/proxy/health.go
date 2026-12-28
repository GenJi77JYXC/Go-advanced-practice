package proxy

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"
)

type HealthChecker struct {
	lb               *Balancer
	client           *http.Client
	path             string
	interval         time.Duration
	timeout          time.Duration
	failThreshold    int32
	recoverThreshold int32
	logf             func(string, ...any)
}

func NewHealthChecker(lb *Balancer, cfg Config) *HealthChecker {
	cfg.normalize()
	return &HealthChecker{
		lb:               lb,
		client:           &http.Client{Timeout: cfg.HealthTimeout},
		path:             cfg.HealthPath,
		interval:         cfg.HealthInterval,
		timeout:          cfg.HealthTimeout,
		failThreshold:    cfg.FailThreshold,
		recoverThreshold: cfg.RecoverThreshold,
		logf:             cfg.Logf,
	}
}

func (hc *HealthChecker) Run(ctx context.Context) {
	if hc.interval <= 0 {
		<-ctx.Done()
		return
	}
	ticker := time.NewTicker(hc.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			hc.checkAll(ctx)
		}
	}
}

func (hc *HealthChecker) checkAll(ctx context.Context) {
	backends := hc.lb.Backends()
	var wg sync.WaitGroup
	for _, b := range backends {
		wg.Add(1)
		go func(node *Backend) {
			defer wg.Done()
			hc.checkOne(ctx, node)
		}(b)
	}
	wg.Wait()
}

func (hc *HealthChecker) checkOne(ctx context.Context, backend *Backend) {
	probeCtx, cancel := context.WithTimeout(ctx, hc.timeout)
	defer cancel()

	probeURL := backend.URL.ResolveReference(&url.URL{Path: hc.path}).String()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, probeURL, nil)
	if err != nil {
		hc.makeFailure(backend)
		return
	}
	resp, err := hc.client.Do(req)
	if err != nil {
		hc.makeFailure(backend)
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	// 200~399 都算健康，否则记一次失败
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		hc.makeSuccess(backend)
	} else {
		hc.makeFailure(backend)
	}
}

func (hc *HealthChecker) makeFailure(b *Backend) {
	b.successCount.Store(0)
	if !b.IsAlive() {
		return
	}
	if b.failCount.Add(1) >= hc.failThreshold {
		b.SetAlive(false)
		b.failCount.Store(0)
		hc.logf("backend %s is down", b.URL)
	}
}

func (hc *HealthChecker) makeSuccess(b *Backend) {
	b.failCount.Store(0)
	if b.IsAlive() {
		return
	}
	if b.successCount.Add(1) >= hc.recoverThreshold {
		b.SetAlive(true)
		b.successCount.Store(0)
		hc.logf("backend %s is up", b.URL)
	}
}
