package pool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// trackedConn 包装 net.Conn，精准统计底层连接创建与关闭次数（防止双关导致计数失真）。
type trackedConn struct {
	net.Conn
	id       int32
	closed   atomic.Bool
	onClosed func()
}

func (c *trackedConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		if c.onClosed != nil {
			c.onClosed()
		}
		return c.Conn.Close()
	}
	return nil
}

func newPipeFactory(t *testing.T) (factory func(context.Context) (net.Conn, error), created *atomic.Int32, closed *atomic.Int32) {
	t.Helper()
	var createdCount atomic.Int32
	var closedCount atomic.Int32

	fn := func(ctx context.Context) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := createdCount.Add(1)
		s, c := net.Pipe()
		t.Cleanup(func() { _ = c.Close() })
		return &trackedConn{
			Conn:     s,
			id:       id,
			onClosed: func() { closedCount.Add(1) },
		}, nil
	}
	return fn, &createdCount, &closedCount
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for condition: %s", msg)
}

func TestNewPool_ConfigValidation(t *testing.T) {
	dummyFactory := func(ctx context.Context) (net.Conn, error) {
		s, c := net.Pipe()
		_ = c.Close()
		return s, nil
	}

	invalidCases := []struct {
		name string
		cfg  Config
	}{
		{"zero MaxActive", Config{MaxActive: 0, Factory: dummyFactory}},
		{"negative MaxActive", Config{MaxActive: -1, Factory: dummyFactory}},
		{"negative MaxIdle", Config{MaxActive: 5, MaxIdle: -1, Factory: dummyFactory}},
		{"negative IdleTimeout", Config{MaxActive: 5, IdleTimeout: -time.Second, Factory: dummyFactory}},
		{"negative MaxLifetime", Config{MaxActive: 5, MaxLifetime: -time.Second, Factory: dummyFactory}},
		{"negative IdleCheckInterval", Config{MaxActive: 5, IdleCheckInterval: -time.Second, Factory: dummyFactory}},
		{"nil Factory", Config{MaxActive: 5, Factory: nil}},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewPool(tc.cfg)
			if !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("NewPool() err = %v, want ErrInvalidConfig", err)
			}
			if p != nil {
				_ = p.Close()
			}
		})
	}

	t.Run("MaxIdle clamped to MaxActive", func(t *testing.T) {
		p, err := NewPool(Config{MaxActive: 2, MaxIdle: 10, Factory: dummyFactory})
		if err != nil {
			t.Fatalf("NewPool() err = %v, want nil", err)
		}
		defer p.Close()
		if p.cfg.MaxIdle != 2 {
			t.Errorf("MaxIdle = %d, want clamped to 2", p.cfg.MaxIdle)
		}
	})
}

func TestPool_ReuseAndDoubleClose(t *testing.T) {
	factory, created, closed := newPipeFactory(t)
	p, err := NewPool(Config{
		MaxActive: 3,
		MaxIdle:   2,
		Factory:   factory,
	})
	if err != nil {
		t.Fatalf("NewPool failed: %v", err)
	}
	defer p.Close()

	// 1. 借出连接并归还，再借出应该复用同一条连接（created 始终为 1）
	c1, err := p.Get(context.Background())
	if err != nil {
		t.Fatalf("Get 1 failed: %v", err)
	}
	id1 := c1.Conn.(*trackedConn).id

	// 故意连续调两次 Close()，验证不会重复还池或弄乱计数
	if err := c1.Close(); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := c1.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}

	if st := p.Stats(); st.Active != 1 || st.Idle != 1 {
		t.Fatalf("after double close Stats = %+v, want Active=1, Idle=1", st)
	}

	c2, err := p.Get(context.Background())
	if err != nil {
		t.Fatalf("Get 2 failed: %v", err)
	}
	if id2 := c2.Conn.(*trackedConn).id; id2 != id1 {
		t.Errorf("expected reused conn id %d, got %d", id1, id2)
	}
	if created.Load() != 1 {
		t.Errorf("created = %d, want 1", created.Load())
	}
	_ = c2.Close()

	// 2. 验证 MaxIdle=2 限制：同时借 3 条再全还，第 3 条超过 MaxIdle 应被销毁
	b1, _ := p.Get(context.Background())
	b2, _ := p.Get(context.Background())
	b3, _ := p.Get(context.Background())
	_ = b1.Close()
	_ = b2.Close()
	_ = b3.Close()

	if st := p.Stats(); st.Active != 2 || st.Idle != 2 {
		t.Errorf("after MaxIdle cap Stats = %+v, want Active=2, Idle=2", st)
	}
	if closed.Load() != 1 {
		t.Errorf("expected 1 excess idle conn to be closed, closed = %d", closed.Load())
	}
}

func TestPool_MaxActiveWaitAndTimeout(t *testing.T) {
	factory, created, closed := newPipeFactory(t)
	p, err := NewPool(Config{
		MaxActive: 2,
		MaxIdle:   2,
		Factory:   factory,
	})
	if err != nil {
		t.Fatalf("NewPool failed: %v", err)
	}

	c1, _ := p.Get(context.Background())
	c2, _ := p.Get(context.Background())

	// 1. 池满，第 3 个请求带 50ms 超时等待应返回 DeadlineExceeded
	ctxTimeout, cancelTimeout := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelTimeout()
	if _, err := p.Get(ctxTimeout); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}

	// 2. 第 4 个请求阻塞排队，20ms 后 c1 归还应立刻唤醒它并直接转交 c1
	gotCh := make(chan *PooledConn, 1)
	errCh := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		c, err := p.Get(ctx)
		if err != nil {
			errCh <- err
			return
		}
		gotCh <- c
	}()

	waitUntil(t, 500*time.Millisecond, func() bool {
		return p.Stats().Waiters == 1
	}, "waiter to enter queue")

	_ = c1.Close()

	select {
	case err := <-errCh:
		t.Fatalf("waiter Get failed: %v", err)
	case c4 := <-gotCh:
		if c4.Conn.(*trackedConn).id != c1.Conn.(*trackedConn).id {
			t.Errorf("expected handoff of conn %d, got %d", c1.Conn.(*trackedConn).id, c4.Conn.(*trackedConn).id)
		}
		_ = c4.Close()
	case <-time.After(time.Second):
		t.Fatalf("waiter did not wake up after release")
	}

	_ = c2.Close()
	_ = p.Close()

	if st := p.Stats(); st.TotalTimeouts != 1 || st.Active != 0 || st.Idle != 0 {
		t.Errorf("unexpected final stats: %+v", st)
	}
	if created.Load() != closed.Load() {
		t.Errorf("conn leak: created=%d, closed=%d", created.Load(), closed.Load())
	}
}

func TestPool_MarkUnusableAndPingEviction(t *testing.T) {
	factory, created, closed := newPipeFactory(t)

	var failFirstPing atomic.Bool
	failFirstPing.Store(true)

	p, err := NewPool(Config{
		MaxActive: 1,
		MaxIdle:   1,
		Factory:   factory,
		Ping: func(conn net.Conn) error {
			// 让 id == 1 的连接在探活时失败
			if conn.(*trackedConn).id == 1 && failFirstPing.Load() {
				return errors.New("broken pipe")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewPool failed: %v", err)
	}
	defer p.Close()

	// 1. 先借出 id=1 并正常归还（进 idle 队列）
	c1, _ := p.Get(context.Background())
	_ = c1.Close()

	// 2. 再借：Ping 发现 id=1 坏了，应自动销毁 id=1 并新建 id=2 返回
	c2, err := p.Get(context.Background())
	if err != nil {
		t.Fatalf("Get after ping failure failed: %v", err)
	}
	if id := c2.Conn.(*trackedConn).id; id != 2 {
		t.Errorf("expected new conn id 2, got %d", id)
	}
	if closed.Load() != 1 {
		t.Errorf("expected broken conn 1 to be closed, closed=%d", closed.Load())
	}

	// 3. 测试 MarkUnusable：标记 id=2 不可用后 Close，应直接销毁不回池
	c2.MarkUnusable()
	_ = c2.Close()

	if st := p.Stats(); st.Active != 0 || st.Idle != 0 {
		t.Errorf("expected Active=0, Idle=0 after MarkUnusable, got %+v", st)
	}
	if created.Load() != 2 || closed.Load() != 2 {
		t.Errorf("expected created=2, closed=2, got created=%d closed=%d", created.Load(), closed.Load())
	}
}

func TestPool_IdleTimeoutMaxLifetimeAndCleaner(t *testing.T) {
	t.Run("background cleaner evicts idle connections", func(t *testing.T) {
		factory, created, closed := newPipeFactory(t)
		p, err := NewPool(Config{
			MaxActive:         2,
			MaxIdle:           2,
			IdleTimeout:       50 * time.Millisecond,
			IdleCheckInterval: 20 * time.Millisecond,
			Factory:           factory,
		})
		if err != nil {
			t.Fatalf("NewPool failed: %v", err)
		}
		defer p.Close()

		c1, _ := p.Get(context.Background())
		c2, _ := p.Get(context.Background())
		_ = c1.Close()
		_ = c2.Close()

		// 不调 Get，等待后台巡检协程自动淘汰全部过期空闲连接
		waitUntil(t, 500*time.Millisecond, func() bool {
			st := p.Stats()
			return st.Idle == 0 && st.Active == 0 && closed.Load() == 2
		}, "background cleaner to evict expired idle conns")

		if created.Load() != 2 {
			t.Errorf("created = %d, want 2", created.Load())
		}
	})

	t.Run("MaxLifetime destroys old connection on release", func(t *testing.T) {
		factory, _, closed := newPipeFactory(t)
		p, err := NewPool(Config{
			MaxActive:   1,
			MaxIdle:     1,
			MaxLifetime: 50 * time.Millisecond,
			Factory:     factory,
		})
		if err != nil {
			t.Fatalf("NewPool failed: %v", err)
		}
		defer p.Close()

		c1, _ := p.Get(context.Background())
		time.Sleep(70 * time.Millisecond) // 持有期间超过最大存活时间
		_ = c1.Close()                    // 归还时应直接销毁，不进 idle

		if st := p.Stats(); st.Active != 0 || st.Idle != 0 {
			t.Errorf("expected expired conn destroyed on release, stats=%+v", st)
		}
		if closed.Load() != 1 {
			t.Errorf("expected closed=1, got %d", closed.Load())
		}
	})
}

func TestPool_CloseWakesWaitersAndHandlesInUse(t *testing.T) {
	factory, created, closed := newPipeFactory(t)
	p, err := NewPool(Config{
		MaxActive: 1,
		MaxIdle:   1,
		Factory:   factory,
	})
	if err != nil {
		t.Fatalf("NewPool failed: %v", err)
	}

	c1, _ := p.Get(context.Background())

	waitErr := make(chan error, 1)
	go func() {
		_, err := p.Get(context.Background())
		waitErr <- err
	}()

	waitUntil(t, 500*time.Millisecond, func() bool {
		return p.Stats().Waiters == 1
	}, "waiter queued before pool close")

	// 关闭连接池：等待者应立即收到 ErrPoolClosed
	if err := p.Close(); err != nil {
		t.Fatalf("Pool.Close failed: %v", err)
	}
	if err := <-waitErr; !errors.Is(err, ErrPoolClosed) {
		t.Errorf("waiter err = %v, want ErrPoolClosed", err)
	}

	// 重复 Close 幂等返回 nil；Close 后再 Get 返回 ErrPoolClosed
	if err := p.Close(); err != nil {
		t.Errorf("second Pool.Close err = %v, want nil", err)
	}
	if _, err := p.Get(context.Background()); !errors.Is(err, ErrPoolClosed) {
		t.Errorf("Get after Close err = %v, want ErrPoolClosed", err)
	}

	// 借出去的 c1 最后归还时，池已关闭，应安全销毁底层连接
	_ = c1.Close()
	if created.Load() != 1 || closed.Load() != 1 {
		t.Errorf("created=%d, closed=%d, want both 1", created.Load(), closed.Load())
	}
}

func TestPool_RealTCPStressAndTimeoutHandoffRace(t *testing.T) {
	// 启动本地真实 TCP Echo 服务端
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(conn)
		}
	}()

	var created, closed atomic.Int32
	p, err := NewPool(Config{
		MaxActive:         5,
		MaxIdle:           3,
		IdleTimeout:       40 * time.Millisecond,
		MaxLifetime:       90 * time.Millisecond,
		IdleCheckInterval: 20 * time.Millisecond,
		Factory: func(ctx context.Context) (net.Conn, error) {
			c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", ln.Addr().String())
			if err != nil {
				return nil, err
			}
			id := created.Add(1)
			return &trackedConn{
				Conn:     c,
				id:       id,
				onClosed: func() { closed.Add(1) },
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewPool failed: %v", err)
	}

	var wg sync.WaitGroup

	// 20 个正常业务协程高频借还并做真实 TCP Echo 读写
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			buf := make([]byte, 32)
			for i := 0; i < 15; i++ {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				conn, err := p.Get(ctx)
				cancel()
				if err != nil {
					t.Errorf("worker %d Get failed: %v", gid, err)
					return
				}

				msg := fmt.Sprintf("ping-%02d-%02d\n", gid, i)
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				if _, err := conn.Write([]byte(msg)); err != nil {
					conn.MarkUnusable()
					_ = conn.Close()
					t.Errorf("worker %d Write failed: %v", gid, err)
					return
				}
				if _, err := io.ReadFull(conn, buf[:len(msg)]); err != nil {
					conn.MarkUnusable()
					_ = conn.Close()
					t.Errorf("worker %d ReadFull failed: %v", gid, err)
					return
				}
				if string(buf[:len(msg)]) != msg {
					conn.MarkUnusable()
					_ = conn.Close()
					t.Errorf("worker %d echo mismatch: got %q, want %q", gid, buf[:len(msg)], msg)
					return
				}
				_ = conn.Close()
				time.Sleep(time.Millisecond)
			}
		}(g)
	}

	// 10 个“极短超时”协程故意与上面的借还碰撞，专门压测超时交接防泄漏
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
				conn, err := p.Get(ctx)
				cancel()
				if err == nil {
					time.Sleep(2 * time.Millisecond)
					_ = conn.Close()
				}
			}
		}()
	}

	wg.Wait()
	_ = p.Close()

	// 终极验收：池关闭后，活跃数为 0，且所有曾经创建过的底层连接必须 100% 关闭无一泄漏！
	if st := p.Stats(); st.Active != 0 || st.Idle != 0 || st.Waiters != 0 {
		t.Errorf("expected all counters 0 after Close, got %+v", st)
	}
	if created.Load() != closed.Load() {
		t.Errorf("connection leak detected! created=%d, closed=%d", created.Load(), closed.Load())
	}
	t.Logf("Stress finished cleanly: TotalGets=%d, TotalTimeouts=%d, Created=%d, Closed=%d",
		p.Stats().TotalGets, p.Stats().TotalTimeouts, created.Load(), closed.Load())
}
