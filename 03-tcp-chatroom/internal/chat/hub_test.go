package chat

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/03-tcp-chatroom/internal/protocol"
)

func startTestChatServer(t *testing.T, readTimeout time.Duration) (addr string, cancel context.CancelFunc, wait func() error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}

	ctx, cancelFn := context.WithCancel(context.Background())
	srv := NewServer(Config{
		ReadTimeout:  readTimeout,
		WriteTimeout: 2 * time.Second,
	})

	serveDone := make(chan struct{})
	var serveErr error
	go func() {
		defer close(serveDone) // 退出时关闭 channel，所有等待者都能立即放行
		serveErr = srv.Serve(ctx, ln)
	}()

	waitFn := func() error {
		<-serveDone
		return serveErr
	}

	t.Cleanup(func() {
		cancelFn()
		if err := waitFn(); err != nil {
			t.Errorf("Server.Serve returned error: %v", err)
		}
	})

	return ln.Addr().String(), cancelFn, waitFn
}
func dialChatClient(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("net.DialTimeout(%q) failed: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func mustWriteFrame(t *testing.T, conn net.Conn, f protocol.Frame) {
	t.Helper()
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := protocol.WriteFrame(conn, f); err != nil {
		t.Fatalf("WriteFrame(%+v) failed: %v", f, err)
	}
}

func mustReadFrame(t *testing.T, conn net.Conn) protocol.Frame {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	f, err := protocol.ReadFrame(conn)
	if err != nil {
		t.Fatalf("ReadFrame() failed: %v", err)
	}
	return f
}

func TestChatRoom_JoinNickWhoChatPrivateLeave(t *testing.T) {
	addr, _, _ := startTestChatServer(t, 5*time.Second)

	// 1. Alice 上线（先收欢迎语，保证已注册进 Hub 再让 Bob 上线）
	connA := dialChatClient(t, addr)
	if f := mustReadFrame(t, connA); f.Type != protocol.TypeSystem || string(f.Payload) != "welcome, your nick is guest-1" {
		t.Fatalf("A welcome = (%d, %q)", f.Type, f.Payload)
	}

	// 2. Bob 上线
	connB := dialChatClient(t, addr)
	if f := mustReadFrame(t, connB); f.Type != protocol.TypeSystem || string(f.Payload) != "welcome, your nick is guest-2" {
		t.Fatalf("B welcome = (%d, %q)", f.Type, f.Payload)
	}
	if f := mustReadFrame(t, connA); f.Type != protocol.TypeSystem || string(f.Payload) != "* guest-2 joined" {
		t.Fatalf("A join notice = (%d, %q)", f.Type, f.Payload)
	}

	// 3. Alice 改名为 alice
	mustWriteFrame(t, connA, protocol.Frame{Type: protocol.TypeNick, Payload: []byte("alice")})
	if f := mustReadFrame(t, connA); string(f.Payload) != "your nick is alice" {
		t.Fatalf("A nick ack = %q", f.Payload)
	}
	if f := mustReadFrame(t, connB); string(f.Payload) != "* guest-1 is now known as alice" {
		t.Fatalf("B nick broadcast = %q", f.Payload)
	}

	// 4. Bob 尝试抢注 alice（应被拒绝），再改为 bob
	mustWriteFrame(t, connB, protocol.Frame{Type: protocol.TypeNick, Payload: []byte("alice")})
	if f := mustReadFrame(t, connB); string(f.Payload) != "nick already exists" {
		t.Fatalf("B duplicate nick reply = %q", f.Payload)
	}
	mustWriteFrame(t, connB, protocol.Frame{Type: protocol.TypeNick, Payload: []byte("bob")})
	if f := mustReadFrame(t, connB); string(f.Payload) != "your nick is bob" {
		t.Fatalf("B nick ack = %q", f.Payload)
	}
	if f := mustReadFrame(t, connA); string(f.Payload) != "* guest-2 is now known as bob" {
		t.Fatalf("A nick broadcast = %q", f.Payload)
	}

	// 5. Alice 查询在线列表 /who
	mustWriteFrame(t, connA, protocol.Frame{Type: protocol.TypeWho})
	if f := mustReadFrame(t, connA); string(f.Payload) != "online nick (2): alice, bob" {
		t.Fatalf("who reply = %q", f.Payload)
	}

	// 6. 群聊广播（Alice 发，Bob 收到）
	mustWriteFrame(t, connA, protocol.Frame{Type: protocol.TypeChat, Payload: []byte("hello everyone")})
	if f := mustReadFrame(t, connB); f.Type != protocol.TypeChat || string(f.Payload) != "[alice]: hello everyone" {
		t.Fatalf("B chat recv = (%d, %q)", f.Type, f.Payload)
	}

	// 7. 私聊（Alice -> Bob，以及向不存在用户私聊）
	mustWriteFrame(t, connA, protocol.Frame{Type: protocol.TypePrivate, Payload: []byte("bob secret msg")})
	if f := mustReadFrame(t, connB); f.Type != protocol.TypePrivate || string(f.Payload) != "[DM from alice]: secret msg" {
		t.Fatalf("B dm recv = (%d, %q)", f.Type, f.Payload)
	}
	mustWriteFrame(t, connB, protocol.Frame{Type: protocol.TypePrivate, Payload: []byte("ghost hi")})
	if f := mustReadFrame(t, connB); string(f.Payload) != "target nick is offline" {
		t.Fatalf("B offline dm reply = %q", f.Payload)
	}

	// 8. Bob 断开连接，Alice 收到离开通知
	_ = connB.Close()
	if f := mustReadFrame(t, connA); f.Type != protocol.TypeSystem || string(f.Payload) != "* bob left" {
		t.Fatalf("A leave notice = (%d, %q)", f.Type, f.Payload)
	}
}

func TestChatRoom_PingKeepAliveAndIdleTimeout(t *testing.T) {
	// 把读超时设成 120ms 方便快速测试
	addr, _, _ := startTestChatServer(t, 120*time.Millisecond)
	conn := dialChatClient(t, addr)
	_ = mustReadFrame(t, conn) // 读走欢迎语

	// 1. 每 60ms 发一次 Ping，连续 3 次（总时长 180ms > 120ms），验证心跳能刷新超时不掉线
	for i := 0; i < 3; i++ {
		time.Sleep(60 * time.Millisecond)
		mustWriteFrame(t, conn, protocol.Frame{Type: protocol.TypePing})
		f := mustReadFrame(t, conn)
		if f.Type != protocol.TypePong {
			t.Fatalf("expected TypePong, got %d", f.Type)
		}
	}

	// 2. 停止发心跳，等待服务端超过 120ms 后自动踢出关闭连接
	_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
	_, err := protocol.ReadFrame(conn)
	if err == nil {
		t.Fatalf("expected connection to be closed after idle timeout, got nil error")
	}
}

func TestChatRoom_SlowClientEvictedWithoutBlockingOthers(t *testing.T) {
	hub := NewHub()
	ctx, cancel := context.WithCancel(context.Background())

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		hub.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	srvSlow, cliSlow := net.Pipe()
	srvNorm, cliNorm := net.Pipe()
	t.Cleanup(func() {
		_ = cliSlow.Close()
		_ = cliNorm.Close()
	})

	slowClient := &Client{
		hub:          hub,
		conn:         srvSlow,
		send:         make(chan protocol.Frame, sendBufferSize),
		writeTimeout: 2 * time.Second,
	}
	normClient := &Client{
		hub:          hub,
		conn:         srvNorm,
		send:         make(chan protocol.Frame, sendBufferSize),
		writeTimeout: 2 * time.Second,
	}

	hub.register <- slowClient
	wg.Add(2)
	go slowClient.readPump(&wg)
	go slowClient.writePump(&wg)

	hub.register <- normClient
	wg.Add(2)
	go normClient.readPump(&wg)
	go normClient.writePump(&wg)

	if f := mustReadFrame(t, cliNorm); !strings.Contains(string(f.Payload), "welcome") {
		t.Fatalf("unexpected normal welcome: %q", f.Payload)
	}

	// 正常客户端连续发送 70 条广播（大于 sendBufferSize=64），触发慢客户端被静默踢出
	for i := 0; i < 70; i++ {
		mustWriteFrame(t, cliNorm, protocol.Frame{
			Type:    protocol.TypeChat,
			Payload: []byte(fmt.Sprintf("burst-%d", i)),
		})
	}

	// 验证 Hub 未被阻塞，且查询在线名单只剩下 guest-2（guest-1 已被踢出）
	mustWriteFrame(t, cliNorm, protocol.Frame{Type: protocol.TypeWho})
	f := mustReadFrame(t, cliNorm)
	if f.Type != protocol.TypeSystem || string(f.Payload) != "online nick (1): guest-2" {
		t.Fatalf("expected only guest-2 online, got (%d, %q)", f.Type, f.Payload)
	}
}

func TestChatRoom_NoGoroutineLeakAfterDisconnect(t *testing.T) {
	base := runtime.NumGoroutine()

	addr, cancel, wait := startTestChatServer(t, 5*time.Second)

	// 三轮「连接 -> 收发 -> 断开」，反复触发 Hub 注册/注销与读写泵的启动与回收
	for round := 0; round < 3; round++ {
		conns := make([]net.Conn, 3)
		for i := range conns {
			conns[i] = dialChatClient(t, addr)
			_ = mustReadFrame(t, conns[i]) // 读走欢迎语，确保该连接已注册进 Hub
		}
		mustWriteFrame(t, conns[0], protocol.Frame{Type: protocol.TypeChat, Payload: []byte("hi")})
		_ = mustReadFrame(t, conns[1]) // 确认广播链路已打通
		for _, c := range conns {
			_ = c.Close()
		}
	}

	// 停机：Serve 内部的 wg.Wait() 会等 Hub 与所有客户端读写泵安全退出
	cancel()
	if err := wait(); err != nil {
		t.Fatalf("Serve() returned error: %v", err)
	}

	// Serve 都返回了，协程数必须回落到基线，否则就是有协程泄漏
	deadline := time.Now().Add(2 * time.Second)
	for {
		if cur := runtime.NumGoroutine(); cur <= base {
			return
		}
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			t.Fatalf("goroutine leak: baseline=%d current=%d\n%s", base, runtime.NumGoroutine(), buf[:n])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestChatRoom_GracefulShutdown(t *testing.T) {
	addr, cancel, wait := startTestChatServer(t, 5*time.Second)

	conns := make([]net.Conn, 3)
	for i := range conns {
		conns[i] = dialChatClient(t, addr)
		_ = mustReadFrame(t, conns[i]) // 读走欢迎语
	}

	// 触发停机
	cancel()

	done := make(chan error, 1)
	go func() { done <- wait() }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve() returned error on shutdown: %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("Serve() did not shut down cleanly within 1s")
	}

	// 读空可能残留的 joined 通知后，所有客户端最终都应收到断开错误（io.EOF 等）
	for i, c := range conns {
		_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		for {
			_, err := protocol.ReadFrame(c)
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					t.Errorf("client %d timed out waiting for connection close", i)
				}
				break
			}
		}
	}
}
