// Package pool implements a reusable network connection pool.
package pool

import (
	"context"
	"errors"
	"net"
	"time"
)

var (
	ErrPoolClosed    = errors.New("conn pool is closed")
	ErrInvalidConfig = errors.New("invalid pool config")
)

type Config struct {
	MaxActive         int                                         // 池子最多允许同时存在多少条连接（借出去的 + 空闲的），必填且必须 > 0
	MaxIdle           int                                         // 空闲队列最多保留几条连接（借还高峰期过后多余的会被释放，不能为负数；如果填得比 MaxActive 还大，自动收敛成 MaxActive）
	IdleTimeout       time.Duration                               // 一条连接在空闲队列里躺多久没人用就过期销毁（0 表示不限制）
	MaxLifetime       time.Duration                               // 一条连接从创建起最多活多久，哪怕一直在高频复用，到点也要退役重建（防止后端负载均衡切了 IP、或 MySQL/防火墙单方面断掉超长连接；0 表示不限制）
	IdleCheckInterval time.Duration                               // 后台定时清理协程的巡检间隔（0 表示不开后台巡检，只在 Get 时懒惰淘汰）
	Factory           func(ctx context.Context) (net.Conn, error) // 建连工厂函数（必填，不能为 nil），由使用方决定怎么连（比如 (&net.Dialer{}).DialContext(ctx, "tcp", addr)，顺带可以在里面做鉴权握手）
	Ping              func(conn net.Conn) error                   // 可选的健康探活函数（比如为 nil 就不检查；不为空时，Get 借出空闲连接前会先探活，坏了就丢掉换下一条）
}

func (c *Config) normalizeAndValidate() error {
	if c.MaxActive <= 0 {
		return ErrInvalidConfig
	}
	if c.MaxIdle < 0 {
		return ErrInvalidConfig
	}
	if c.MaxIdle > c.MaxActive {
		c.MaxIdle = c.MaxActive
	}
	if c.IdleTimeout < 0 {
		return ErrInvalidConfig
	}
	if c.MaxLifetime < 0 {
		return ErrInvalidConfig
	}
	if c.IdleCheckInterval < 0 {
		return ErrInvalidConfig
	}
	if c.Factory == nil {
		return ErrInvalidConfig
	}
	return nil
}

type Stats struct {
	Active        int   // 当前活跃总连接数（在用 + 空闲）
	Idle          int   // 当前空闲队列连接数
	Waiters       int   // 当前正在排队等待的协程数
	TotalGets     int64 // 累计借出成功次数
	TotalTimeouts int64 // 累计等待超时/取消次数
	Closed        bool  // 池子是否已关闭
}
