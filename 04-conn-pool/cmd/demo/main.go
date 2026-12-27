// Command demo compares short-lived connections with pooled connections.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/04-conn-pool/internal/pool"
)

func main() {
	totalReqs := flag.Int("n", 2000, "total echo requests")
	workers := flag.Int("c", 40, "concurrent client workers")
	maxActive := flag.Int("max-active", 10, "pool MaxActive connections")
	flag.Parse()

	// 1. 启动本地 TCP Echo 服务端，精确统计一共被建立了多少次 TCP 连接
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen failed: %v\n", err)
		os.Exit(1)
	}
	defer ln.Close()

	var accepted atomic.Int64
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(conn)
		}
	}()

	addr := ln.Addr().String()
	fmt.Printf("Benchmarking %d requests with %d concurrent workers (server=%s)...\n\n",
		*totalReqs, *workers, addr)

	// 2. 基准对比 A：不用连接池（每次请求新建短连接）
	accepted.Store(0)
	shortElapsed := runRequests(*totalReqs, *workers, func() error {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			return err
		}
		defer conn.Close()
		return doEcho(conn)
	})
	shortConns := accepted.Load()
	shortQPS := float64(*totalReqs) / shortElapsed.Seconds()

	// 3. 基准对比 B：使用连接池
	accepted.Store(0)
	p, err := pool.NewPool(pool.Config{
		MaxActive:         *maxActive,
		MaxIdle:           *maxActive,
		IdleTimeout:       30 * time.Second,
		MaxLifetime:       5 * time.Minute,
		IdleCheckInterval: 10 * time.Second,
		Factory: func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", addr)
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "NewPool failed: %v\n", err)
		os.Exit(1)
	}

	poolElapsed := runRequests(*totalReqs, *workers, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := p.Get(ctx)
		if err != nil {
			return err
		}
		defer conn.Close() // 自动归还池中
		if err := doEcho(conn); err != nil {
			conn.MarkUnusable()
			return err
		}
		return nil
	})
	poolConns := accepted.Load()
	poolQPS := float64(*totalReqs) / poolElapsed.Seconds()
	st := p.Stats()
	_ = p.Close()

	// 4. 打印对比结果
	fmt.Printf("[1] 短连接直连 (No Pool) : 耗时=%-10s  QPS=%-9.1f  服务端建连数=%d\n",
		shortElapsed.Round(time.Millisecond), shortQPS, shortConns)
	fmt.Printf("[2] 连接池复用 (Max=%d)   : 耗时=%-10s  QPS=%-9.1f  服务端建连数=%d (TotalGets=%d)\n",
		*maxActive, poolElapsed.Round(time.Millisecond), poolQPS, poolConns, st.TotalGets)
	fmt.Printf("\n结论：连接池减少建连 %.1fx，吞吐提升 %.2fx！\n",
		float64(shortConns)/float64(poolConns), poolQPS/shortQPS)
}

func runRequests(total, workers int, fn func() error) time.Duration {
	jobs := make(chan struct{}, total)
	for i := 0; i < total; i++ {
		jobs <- struct{}{}
	}
	close(jobs)

	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				if err := fn(); err != nil {
					fmt.Fprintf(os.Stderr, "request error: %v\n", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	return time.Since(start)
}

func doEcho(conn net.Conn) error {
	const msg = "hello-pool\n"
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte(msg)); err != nil {
		return err
	}
	var buf [len(msg)]byte
	_, err := io.ReadFull(conn, buf[:])
	return err
}
