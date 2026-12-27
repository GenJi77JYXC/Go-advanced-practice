package pool

import (
	"context"
	"net"
	"sync"
	"time"
)

type idleConn struct {
	conn      net.Conn
	createdAt time.Time
	idleSince time.Time
}

type connResult struct {
	conn      net.Conn
	createdAt time.Time
	err       error
}

type Pool struct {
	cfg           Config
	mu            sync.Mutex
	idle          []idleConn
	waiters       []chan connResult
	active        int
	totalGets     int64
	totalTimeouts int64
	closed        bool

	stopCh    chan struct{}
	cleanerWg sync.WaitGroup
}

func NewPool(cfg Config) (*Pool, error) {
	if err := cfg.normalizeAndValidate(); err != nil {
		return nil, err
	}
	p := &Pool{
		cfg:    cfg,
		stopCh: make(chan struct{}),
	}
	if cfg.IdleCheckInterval > 0 && (cfg.IdleTimeout > 0 || cfg.MaxLifetime > 0) {
		p.cleanerWg.Add(1)
		go p.runCleaner()
	}
	return p, nil
}

func (p *Pool) Get(ctx context.Context) (*PooledConn, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrPoolClosed
		}
		if err := ctx.Err(); err != nil {
			p.totalTimeouts++
			p.mu.Unlock()
			return nil, err
		}

		// 【路 1：快路径】从 idle 栈顶弹出（LIFO：优先复用热连接，让冷连接自然过期）
		if n := len(p.idle); n > 0 {
			ic := p.idle[n-1]
			p.idle = p.idle[:n-1]

			// 1.1 检查 IdleTimeout / MaxLifetime
			if p.isExpired(ic, time.Now()) {
				p.active--
				p.wakeWaiterLocked()
				p.mu.Unlock()
				_ = ic.conn.Close() // 锁外关连接
				continue
			}

			// 1.2 若配了 Ping，解锁后在锁外做网络探活
			pingFn := p.cfg.Ping
			if pingFn == nil {
				p.totalGets++
				p.mu.Unlock()
				return p.wrapConn(ic.conn, ic.createdAt), nil
			}
			p.mu.Unlock()

			if err := pingFn(ic.conn); err != nil {
				_ = ic.conn.Close()
				p.mu.Lock()
				p.active--
				p.wakeWaiterLocked()
				p.mu.Unlock()
				continue
			}

			p.mu.Lock()
			if p.closed {
				p.active--
				p.mu.Unlock()
				_ = ic.conn.Close()
				return nil, ErrPoolClosed
			}
			p.totalGets++
			p.mu.Unlock()
			return p.wrapConn(ic.conn, ic.createdAt), nil
		}

		// 【路 2：新建路径】未达上限，先占坑 active++，再锁外建连
		if p.active < p.cfg.MaxActive {
			p.active++
			p.mu.Unlock()

			conn, err := p.cfg.Factory(ctx)
			if err != nil {
				p.mu.Lock()
				p.active--
				p.wakeWaiterLocked() // 建连失败把名额让出来，唤醒排队者
				p.mu.Unlock()
				return nil, err
			}

			now := time.Now()
			p.mu.Lock()
			if p.closed {
				p.active--
				p.mu.Unlock()
				_ = conn.Close()
				return nil, ErrPoolClosed
			}
			p.totalGets++
			p.mu.Unlock()
			return p.wrapConn(conn, now), nil
		}

		// 【路 3：排队路径】池满，挂入专属缓冲通道 reqCh（缓冲必须为 1！）
		reqCh := make(chan connResult, 1)
		p.waiters = append(p.waiters, reqCh)
		p.mu.Unlock()

		select {
		case res := <-reqCh:
			if res.err != nil {
				return nil, res.err
			}
			if res.conn == nil {
				// 收到“空唤醒信号”（说明刚才有连接被销毁腾出名额），重走循环去新建
				continue
			}
			p.mu.Lock()
			if p.closed {
				p.active--
				p.mu.Unlock()
				_ = res.conn.Close()
				return nil, ErrPoolClosed
			}
			p.totalGets++
			p.mu.Unlock()
			return p.wrapConn(res.conn, res.createdAt), nil

		case <-ctx.Done():
			p.mu.Lock()
			removed := p.removeWaiterLocked(reqCh)
			p.totalTimeouts++
			p.mu.Unlock()

			// ⚠️ 核心防泄漏：如果 removed == false，说明就在刚才那一微秒 release() 已经把连接塞进 reqCh 了！
			if !removed {
				res := <-reqCh
				if res.conn != nil {
					_ = p.release(res.conn, res.createdAt, false)
				} else if res.err == nil {
					// 如果收到的是空唤醒票据但自己已经超时，把票据转交给下一位排队者
					p.mu.Lock()
					p.wakeWaiterLocked()
					p.mu.Unlock()
				}
			}
			return nil, ctx.Err()
		}
	}
}

func (p *Pool) release(conn net.Conn, createdAt time.Time, unusable bool) error {
	now := time.Now()
	p.mu.Lock()

	// 1. 池已关 / 坏连接 / 超过最大存活期：销毁并释放名额
	if p.closed || unusable || (p.cfg.MaxLifetime > 0 && now.Sub(createdAt) >= p.cfg.MaxLifetime) {
		p.active--
		if !p.closed {
			p.wakeWaiterLocked()
		}
		p.mu.Unlock()
		return conn.Close()
	}

	// 2. 有人在排队：锁内直接塞入第一个 waiter 的缓冲通道（cap=1 绝不阻塞）
	if len(p.waiters) > 0 {
		reqCh := p.waiters[0]
		p.waiters[0] = nil // 置空防底层数组内存泄漏
		p.waiters = p.waiters[1:]
		if len(p.waiters) == 0 {
			p.waiters = nil
		}
		reqCh <- connResult{conn: conn, createdAt: createdAt}
		p.mu.Unlock()
		return nil
	}

	// 3. 没人排队：空闲队列已满则淘汰，否则入队
	if len(p.idle) >= p.cfg.MaxIdle {
		p.active--
		p.mu.Unlock()
		return conn.Close()
	}

	p.idle = append(p.idle, idleConn{
		conn:      conn,
		createdAt: createdAt,
		idleSince: now,
	})
	p.mu.Unlock()
	return nil
}

func (p *Pool) wrapConn(conn net.Conn, createdAt time.Time) *PooledConn {
	return &PooledConn{
		Conn:      conn,
		pool:      p,
		createdAt: createdAt,
	}
}

func (p *Pool) isExpired(ic idleConn, now time.Time) bool {
	if p.cfg.IdleTimeout > 0 && now.Sub(ic.idleSince) >= p.cfg.IdleTimeout {
		return true
	}
	if p.cfg.MaxLifetime > 0 && now.Sub(ic.createdAt) >= p.cfg.MaxLifetime {
		return true
	}
	return false
}

// wakeWaiterLocked 在空出名额（无现成连接可交接）时唤醒第一个等待者重试建连
func (p *Pool) wakeWaiterLocked() {
	if len(p.waiters) == 0 {
		return
	}
	reqCh := p.waiters[0]
	p.waiters[0] = nil
	p.waiters = p.waiters[1:]
	if len(p.waiters) == 0 {
		p.waiters = nil
	}
	reqCh <- connResult{} // conn=nil, err=nil 触发对方 continue 重试
}

func (p *Pool) removeWaiterLocked(target chan connResult) bool {
	for i, ch := range p.waiters {
		if ch == target {
			copy(p.waiters[i:], p.waiters[i+1:])
			p.waiters[len(p.waiters)-1] = nil
			p.waiters = p.waiters[:len(p.waiters)-1]
			if len(p.waiters) == 0 {
				p.waiters = nil
			}
			return true
		}
	}
	return false
}

func (p *Pool) runCleaner() {
	defer p.cleanerWg.Done()
	ticker := time.NewTicker(p.cfg.IdleCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			p.evictExpired()
		case <-p.stopCh:
			return
		}
	}
}

func (p *Pool) evictExpired() {
	now := time.Now()
	var toClose []net.Conn

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	kept := p.idle[:0]
	for _, ic := range p.idle {
		if p.isExpired(ic, now) {
			toClose = append(toClose, ic.conn)
			p.active--
		} else {
			kept = append(kept, ic)
		}
	}
	p.idle = kept
	p.mu.Unlock()

	for _, c := range toClose {
		_ = c.Close()
	}
}

func (p *Pool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	close(p.stopCh)

	idle := p.idle
	p.idle = nil
	p.active -= len(idle)

	waiters := p.waiters
	p.waiters = nil
	for _, ch := range waiters {
		ch <- connResult{err: ErrPoolClosed}
	}
	p.mu.Unlock()

	// 锁外关掉所有空闲连接，并等待后台巡检协程安全退出
	for _, ic := range idle {
		_ = ic.conn.Close()
	}
	p.cleanerWg.Wait()
	return nil
}

func (p *Pool) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Stats{
		Active:        p.active,
		Idle:          len(p.idle),
		Waiters:       len(p.waiters),
		TotalGets:     p.totalGets,
		TotalTimeouts: p.totalTimeouts,
		Closed:        p.closed,
	}
}
