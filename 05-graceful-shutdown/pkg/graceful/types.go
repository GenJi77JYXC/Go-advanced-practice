// Package graceful coordinates orderly application shutdown.
package graceful

import (
	"context"
	"errors"
	"log"
	"os"
	"syscall"
	"time"
)

var (
	ErrShutdownTimeout = errors.New("graceful shutdown timed out")
	ErrForceShutdown   = errors.New("forced shutdown by second signal")
)

// Stage 定义停机阶段顺序：Ingress -> Worker -> Resource
type Stage int

const (
	StageIngress  Stage = iota // 1. 流量入口（HTTP/TCP/gRPC Server）
	StageWorker                // 2. 后台工作协程（Worker/MQ 消费者）
	StageResource              // 3. 底层资源（连接池、DB、日志刷盘）
)

// Hook 是统一的停机清理函数签名，必须响应 ctx 超时
type Hook func(ctx context.Context) error

// Server 抽象出支持优雅停机的服务接口（标准库 *http.Server 原生满足此接口！）
type Server interface {
	Shutdown(ctx context.Context) error
}

type Config struct {
	ShutdownTimeout time.Duration                 // 优雅停机总超时时间（默认 10s）
	Signals         []os.Signal                   // 监听的系统信号（默认 os.Interrupt, syscall.SIGTERM）
	Logf            func(format string, a ...any) // 可选日志输出回调（方便接入外部日志或测试静默）
}

func (c *Config) normalize() {
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = 10 * time.Second
	}
	if len(c.Signals) == 0 {
		c.Signals = []os.Signal{os.Interrupt, syscall.SIGTERM}
	}
	if c.Logf == nil {
		c.Logf = log.Printf
	}
}
