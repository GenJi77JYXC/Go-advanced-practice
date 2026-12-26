package chat

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/03-tcp-chatroom/internal/protocol"
)

type Config struct {
	Addr         string
	ReadTimeout  time.Duration // 空闲/心跳读取超时（如 30s；测试时可设 100ms）
	WriteTimeout time.Duration // 单帧写入超时（如 5s）
}

type Server struct {
	cfg Config
	hub *Hub
}

func NewServer(cfg Config) *Server {
	if cfg.Addr == "" {
		cfg.Addr = ":9000"
	}
	if cfg.ReadTimeout <= 0 {
		cfg.ReadTimeout = 30 * time.Second
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 5 * time.Second
	}
	return &Server{
		cfg: cfg,
		hub: NewHub(),
	}
}

// ListenAndServe 绑定地址并开始服务，直到 ctx 被取消且所有连接优雅退出。
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

// Serve 在已有 Listener 上提供服务（拆分出来非常方便单元测试传入 :0 随机端口）。
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	var wg sync.WaitGroup

	// 1. 启动 Hub 调度中心
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.hub.Run(ctx)
	}()

	// 2. 启动监听关闭器：ctx 取消时主动 Close(ln)，把阻塞在 Accept() 上的主循环唤醒
	serveDone := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			_ = ln.Close()
		case <-serveDone:
		}
	}()

	// 3. 主循环接收新连接
	for {
		conn, err := ln.Accept()
		if err != nil {
			close(serveDone) // 通知监听关闭器退出
			wg.Wait()        // 优雅停机：死等 Hub 和所有客户端读写协程全部安全撤退
			if ctx.Err() != nil {
				return nil // 正常的 ctx 取消停机不视为错误
			}
			return err
		}

		client := &Client{
			hub:          s.hub,
			conn:         conn,
			send:         make(chan protocol.Frame, sendBufferSize),
			readTimeout:  s.cfg.ReadTimeout,
			writeTimeout: s.cfg.WriteTimeout,
		}

		// 投递给 Hub 注册（监听 hub.done 防止停机瞬间阻塞）
		select {
		case s.hub.register <- client:
		case <-s.hub.done:
			client.closeConn()
			continue
		}

		wg.Add(2)
		go client.readPump(&wg)
		go client.writePump(&wg)
	}
}
