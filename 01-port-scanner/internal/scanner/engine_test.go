package scanner

import (
	"context"
	"io"
	"net"
	"reflect"
	"sort"
	"testing"
	"time"
)

// closedPort 申请一个空闲端口后立刻释放，返回一个确定无人监听的端口号。
func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// serveOnce 在已绑定的 ln 上只接受一次连接并执行 handler；
// 测试结束时自动关闭监听并等待 handler 返回。
func serveOnce(t *testing.T, ln net.Listener, handler func(conn net.Conn)) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		handler(conn)
	}()

	t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
}

func TestRunEmptyConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{name: "nil targets", cfg: Config{Ports: []int{80}, Timeout: time.Second}},
		{name: "nil ports", cfg: Config{Targets: []string{"127.0.0.1"}, Timeout: time.Second}},
		{name: "both empty", cfg: Config{Timeout: time.Second}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Run(context.Background(), tc.cfg); got != nil {
				t.Errorf("Run() = %+v, want nil", got)
			}
		})
	}
}

func TestRunOpenAndClosedPorts(t *testing.T) {
	// 三个开放端口：主动发 SSH Banner、主动发 HTTP Banner、静默服务；外加一个关闭端口
	_, sshPort := startTestTCPServer(t, func(conn net.Conn) {
		_, _ = conn.Write([]byte("SSH-2.0-OpenSSH_9.0\r\n"))
	})
	_, httpPort := startTestTCPServer(t, func(conn net.Conn) {
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"))
	})
	_, silentPort := startTestTCPServer(t, func(conn net.Conn) {
		_, _ = io.Copy(io.Discard, conn)
	})
	closed := closedPort(t)

	// 端口故意乱序传入，同时验证结果按端口升序排列
	got := Run(context.Background(), Config{
		Targets:     []string{"127.0.0.1"},
		Ports:       []int{silentPort, closed, httpPort, sshPort},
		Concurrency: 4,
		Timeout:     100 * time.Millisecond,
		GrabBanner:  true,
	})

	want := []Result{
		{IP: "127.0.0.1", Port: sshPort, Service: "ssh", Banner: "SSH-2.0-OpenSSH_9.0"},
		{IP: "127.0.0.1", Port: httpPort, Service: "http", Banner: "HTTP/1.1 200 OK"},
		{IP: "127.0.0.1", Port: silentPort, Service: detectService(silentPort, ""), Banner: ""},
	}
	sort.Slice(want, func(i, j int) bool { return want[i].Port < want[j].Port })

	if !reflect.DeepEqual(got, want) {
		t.Errorf("Run() = %+v, want %+v", got, want)
	}
}

func TestRunAllPortsClosedReturnsNil(t *testing.T) {
	got := Run(context.Background(), Config{
		Targets:     []string{"127.0.0.1"},
		Ports:       []int{closedPort(t)},
		Concurrency: 2,
		Timeout:     time.Second,
	})
	if got != nil {
		t.Errorf("Run() = %+v, want nil when all ports are closed", got)
	}
}

func TestRunGrabBannerDisabled(t *testing.T) {
	_, port := startTestTCPServer(t, func(conn net.Conn) {
		_, _ = conn.Write([]byte("SSH-2.0-OpenSSH_9.0\r\n"))
		_, _ = io.Copy(io.Discard, conn)
	})

	got := Run(context.Background(), Config{
		Targets:     []string{"127.0.0.1"},
		Ports:       []int{port},
		Concurrency: 1,
		Timeout:     time.Second,
		GrabBanner:  false,
	})

	// 关闭 Banner 抓取后，服务名只能靠端口号兜底，随机端口识别为 unknown
	want := []Result{
		{IP: "127.0.0.1", Port: port, Service: detectService(port, ""), Banner: ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Run() = %+v, want %+v", got, want)
	}
}

func TestRunSortsByIPThenPort(t *testing.T) {
	// 127.0.0.1 开两个端口，127.0.0.2 开一个端口。
	// 部分平台默认不允许绑定 127.0.0.2（如 macOS 需手动添加别名地址），绑定失败则跳过。
	_, portA := startTestTCPServer(t, func(conn net.Conn) {
		_, _ = io.Copy(io.Discard, conn)
	})
	_, portB := startTestTCPServer(t, func(conn net.Conn) {
		_, _ = io.Copy(io.Discard, conn)
	})

	var portC int
	for {
		ln, err := net.Listen("tcp", "127.0.0.2:0")
		if err != nil {
			t.Skipf("cannot listen on 127.0.0.2 on this platform: %v", err)
		}
		portC = ln.Addr().(*net.TCPAddr).Port
		if portC == portA || portC == portB {
			// 跨 IP 撞上同一端口号会让 cross product 出现重复任务，换一个端口
			_ = ln.Close()
			continue
		}
		serveOnce(t, ln, func(conn net.Conn) {
			_, _ = io.Copy(io.Discard, conn)
		})
		break
	}

	// targets 与 ports 都故意乱序传入
	got := Run(context.Background(), Config{
		Targets:     []string{"127.0.0.2", "127.0.0.1"},
		Ports:       []int{portB, portC, portA},
		Concurrency: 6,
		Timeout:     time.Second,
	})

	low, high := portA, portB
	if low > high {
		low, high = high, low
	}
	// 期望顺序：先按 IP 字节序（127.0.0.1 < 127.0.0.2），同 IP 内按端口升序；
	// 127.0.0.2:portA、127.0.0.2:portB、127.0.0.1:portC 都是关闭组合，不应出现在结果里
	want := []Result{
		{IP: "127.0.0.1", Port: low, Service: detectService(low, "")},
		{IP: "127.0.0.1", Port: high, Service: detectService(high, "")},
		{IP: "127.0.0.2", Port: portC, Service: detectService(portC, "")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Run() = %+v, want %+v", got, want)
	}
}

func TestRunNormalizesConcurrency(t *testing.T) {
	// Concurrency 为 0/负数时应回落默认值，大于任务总数时应收敛到任务数，均需正常完成扫描
	tests := []struct {
		name        string
		concurrency int
	}{
		{name: "zero falls back to default", concurrency: 0},
		{name: "negative falls back to default", concurrency: -3},
		{name: "larger than total tasks", concurrency: 1000},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, port := startTestTCPServer(t, func(conn net.Conn) {
				_, _ = io.Copy(io.Discard, conn)
			})

			got := Run(context.Background(), Config{
				Targets:     []string{"127.0.0.1"},
				Ports:       []int{port},
				Concurrency: tc.concurrency,
				Timeout:     time.Second,
			})
			if len(got) != 1 || got[0].IP != "127.0.0.1" || got[0].Port != port {
				t.Errorf("Run() = %+v, want single open port 127.0.0.1:%d", got, port)
			}
		})
	}
}

func TestRunPreCanceledContext(t *testing.T) {
	_, port := startTestTCPServer(t, func(conn net.Conn) {
		_, _ = io.Copy(io.Discard, conn)
	})

	// 用重复端口制造 50 个任务；若 Run 不响应取消会真的发起大量拨号
	ports := make([]int, 50)
	for i := range ports {
		ports[i] = port
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 进入 Run 之前就已取消

	start := time.Now()
	got := Run(ctx, Config{
		Targets:     []string{"127.0.0.1"},
		Ports:       ports,
		Concurrency: 8,
		Timeout:     5 * time.Second,
	})
	elapsed := time.Since(start)

	if len(got) != 0 {
		t.Errorf("Run() returned %d results, want 0 with pre-canceled context", len(got))
	}
	if elapsed > time.Second {
		t.Errorf("Run() took %v with pre-canceled context, want < 1s", elapsed)
	}
}

func TestRunCancelsInFlightDial(t *testing.T) {
	// 192.0.2.1 属于 RFC 5737 保留的文档示例网段，正常情况下不可达：
	// 建连要么阻塞到超时，要么立刻报网络不可达，两种环境都只考察 Run 能在取消后及时返回。
	ports := make([]int, 64)
	for i := range ports {
		ports[i] = 80 + i
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel) // 模拟扫描中途按下 Ctrl+C

	start := time.Now()
	got := Run(ctx, Config{
		Targets:     []string{"192.0.2.1"},
		Ports:       ports,
		Concurrency: 4,
		Timeout:     3 * time.Second,
	})
	elapsed := time.Since(start)

	if len(got) != 0 {
		t.Errorf("Run() against unreachable target returned %d results, want 0", len(got))
	}
	// 若不响应取消，64 个端口 / 4 并发 × 3s 超时 ≈ 48s
	if elapsed > 2*time.Second {
		t.Errorf("Run() took %v, want < 2s after context canceled at 50ms", elapsed)
	}
}
