package pool

import (
	"net"
	"sync"
	"time"
)

type PooledConn struct {
	net.Conn  // 内嵌接口：自动继承 Read、Write、SetDeadline 等所有方法！
	pool      *Pool
	createdAt time.Time  // 这条底层连接的出生时间（传给 pool 算 MaxLifetime）
	mu        sync.Mutex // 保护下面两个状态标记
	unusable  bool       // 是否被标记为“已损坏”
	closed    bool       // 防呆：防止业务方对同一次借出的连接调两次 Close()！
}

func (p *PooledConn) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	unusable := p.unusable
	p.mu.Unlock()
	return p.pool.release(p.Conn, p.createdAt, unusable)
}

func (p *PooledConn) MarkUnusable() {
	p.mu.Lock()
	p.unusable = true
	p.mu.Unlock()
}
