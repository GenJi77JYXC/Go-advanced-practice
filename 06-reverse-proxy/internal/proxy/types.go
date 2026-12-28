// Package proxy implements a load-balanced HTTP reverse proxy.
package proxy

import (
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

type LBStrategy string

const (
	StrategyRoundRobin LBStrategy = "round_robin"
	StrategyWeighted   LBStrategy = "weighted"
)

type BackendConfig struct {
	RawURL string // 后端地址，如 "http://127.0.0.1:9001"
	Weight int    // 权重（默认 1，仅 weighted 策略生效）
}

type Backend struct {
	URL           *url.URL
	Weight        int
	currentWeight int          // 平滑加权轮询专用（由 Balancer 互斥锁保护）
	alive         atomic.Bool  // 当前是否健康可调度
	failCount     atomic.Int32 // 连续健康检查失败次数
	successCount  atomic.Int32 // 连续健康检查成功次数
}

func (b *Backend) IsAlive() bool {
	return b.alive.Load()
}
func (b *Backend) SetAlive(v bool) {
	b.alive.Store(v)
}

type Config struct {
	Backends              []BackendConfig
	Strategy              LBStrategy
	DialTimeout           time.Duration // 后端建连超时（默认 3s）
	ResponseHeaderTimeout time.Duration // 等后端响应头超时（默认 10s）
	HealthPath            string        // 健康检查路径（默认 "/healthz"）
	HealthInterval        time.Duration // 主动巡检间隔（0 表示不启动后台巡检）
	HealthTimeout         time.Duration // 单次健康探测超时（默认 1s）
	FailThreshold         int32         // 连续失败几次摘除（默认 3）
	RecoverThreshold      int32         // 连续成功几次恢复（默认 2）
	MaxRetries            int           // 单次请求建连失败故障转移重试次数
	Logf                  func(format string, a ...any)
}

func (c *Config) normalize() {
	if c.Strategy == "" {
		c.Strategy = StrategyRoundRobin
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = 3 * time.Second
	}
	if c.ResponseHeaderTimeout <= 0 {
		c.ResponseHeaderTimeout = 10 * time.Second
	}
	if strings.TrimSpace(c.HealthPath) == "" {
		c.HealthPath = "/healthz"
	}
	if c.HealthTimeout <= 0 {
		c.HealthTimeout = time.Second
	}
	if c.FailThreshold <= 0 {
		c.FailThreshold = 3
	}
	if c.RecoverThreshold <= 0 {
		c.RecoverThreshold = 2
	}
	if c.MaxRetries < 0 {
		c.MaxRetries = 0
	}
	if c.Logf == nil {
		c.Logf = log.Printf
	}
}

// NewGatewayWithConfig 是方便外部一键组装 Balancer + HealthChecker + Gateway 的工厂函数
func ParseBackends(cfgs []BackendConfig) ([]*Backend, error) {
	if len(cfgs) == 0 {
		return nil, errors.New("at least one backend is required")
	}
	out := make([]*Backend, 0, len(cfgs))
	for _, bc := range cfgs {
		raw := strings.TrimSpace(bc.RawURL)
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("invalid backend url %q (expected http:// or https://)", bc.RawURL)
		}
		w := bc.Weight
		if w <= 0 {
			w = 1
		}
		b := &Backend{
			URL:    u,
			Weight: w,
		}
		b.SetAlive(true) // ⚠️ 关键：atomic.Bool 默认零值是 false，新建节点必须显式标为存活
		out = append(out, b)
	}
	return out, nil
}
