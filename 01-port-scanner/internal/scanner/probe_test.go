package scanner

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// startTestTCPServer 在 127.0.0.1 的随机端口启动一个只接受一次连接的服务端。
// handler 在独立 goroutine 中执行；测试结束时自动关闭监听并等待 handler 返回。
func startTestTCPServer(t *testing.T, handler func(conn net.Conn)) (addr string, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)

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

	return tcpAddr.String(), tcpAddr.Port
}

// dialTestTCPServer 连接本地测试服务端，并在测试结束时关闭连接。
func dialTestTCPServer(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("net.DialTimeout(%q) failed: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestSanitizeBanner(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		// 正常场景
		{
			name:  "empty input",
			input: "",
			want:  "",
		},
		{
			name:  "plain text unchanged",
			input: "SSH-2.0-OpenSSH_9.0",
			want:  "SSH-2.0-OpenSSH_9.0",
		},
		{
			name:  "strips trailing newline",
			input: "SSH-2.0-OpenSSH_9.0\r\n",
			want:  "SSH-2.0-OpenSSH_9.0",
		},
		{
			name:  "keeps only first line",
			input: "HTTP/1.1 200 OK\r\nServer: nginx\r\n\r\n",
			want:  "HTTP/1.1 200 OK",
		},
		{
			name:  "replaces tab and carriage return with space",
			input: "220\tsmtp\rexample",
			want:  "220 smtp example",
		},
		{
			name:  "trims surrounding whitespace",
			input: "   hello   ",
			want:  "hello",
		},
		{
			name:  "trims whitespace after tab conversion",
			input: "\t hello \r\n",
			want:  "hello",
		},
		{
			name:  "keeps printable unicode",
			input: "欢迎光临",
			want:  "欢迎光临",
		},

		// 控制字符过滤
		{
			name:  "drops non-printable control chars",
			input: "abc\x00\x01\x02def",
			want:  "abcdef",
		},
		{
			name:  "control chars only becomes empty",
			input: "\x00\x01\x02",
			want:  "",
		},

		// 截断边界
		{
			name:  "exactly 80 bytes not truncated",
			input: strings.Repeat("a", 80),
			want:  strings.Repeat("a", 80),
		},
		{
			name:  "over 80 bytes truncated with ellipsis",
			input: strings.Repeat("a", 81),
			want:  strings.Repeat("a", 80) + "...",
		},
		{
			name:  "trim before length check",
			input: "   " + strings.Repeat("b", 80) + "   ",
			want:  strings.Repeat("b", 80),
		},
		{
			name:  "long first line truncated",
			input: strings.Repeat("c", 100) + "\r\nsecond line",
			want:  strings.Repeat("c", 80) + "...",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeBanner(tc.input); got != tc.want {
				t.Errorf("sanitizeBanner(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestDetectService(t *testing.T) {
	tests := []struct {
		name   string
		port   int
		banner string
		want   string
	}{
		// Banner 精准识别
		{
			name:   "ssh banner",
			port:   2222,
			banner: "SSH-2.0-OpenSSH_9.0",
			want:   "ssh",
		},
		{
			name:   "banner matching is case insensitive",
			port:   2222,
			banner: "ssh-2.0-dropbear",
			want:   "ssh",
		},
		{
			name:   "http banner",
			port:   9999,
			banner: "HTTP/1.1 200 OK",
			want:   "http",
		},
		{
			name:   "ftp banner",
			port:   9999,
			banner: "220 (vsFTPd 3.0.3)",
			want:   "ftp",
		},
		{
			name:   "smtp banner",
			port:   9999,
			banner: "220 mail.example.com ESMTP Postfix",
			want:   "smtp",
		},
		{
			name:   "mysql banner",
			port:   9999,
			banner: "5.7.30-MySQL Community Server",
			want:   "mysql",
		},
		{
			name:   "mariadb banner",
			port:   9999,
			banner: "5.5.5-10.3.27-MariaDB",
			want:   "mysql",
		},
		{
			name:   "redis banner",
			port:   9999,
			banner: "-ERR unknown command 'GET'",
			want:   "redis",
		},
		{
			name:   "vnc banner",
			port:   9999,
			banner: "RFB 003.008",
			want:   "vnc",
		},

		// Banner 优先于端口号
		{
			name:   "banner takes priority over common port",
			port:   80,
			banner: "SSH-2.0-OpenSSH_9.0",
			want:   "ssh",
		},
		{
			name:   "rules follow declared order",
			port:   9999,
			banner: "SSH-2.0 proxy for HTTP/1.1",
			want:   "ssh",
		},

		// 端口号兜底
		{
			name:   "no banner falls back to port 22",
			port:   22,
			banner: "",
			want:   "ssh",
		},
		{
			name:   "no banner falls back to port 80",
			port:   80,
			banner: "",
			want:   "http",
		},
		{
			name:   "no banner falls back to port 443",
			port:   443,
			banner: "",
			want:   "https",
		},
		{
			name:   "no banner falls back to port 3306",
			port:   3306,
			banner: "",
			want:   "mysql",
		},
		{
			name:   "no banner falls back to port 6379",
			port:   6379,
			banner: "",
			want:   "redis",
		},
		{
			name:   "no banner falls back to port 8080",
			port:   8080,
			banner: "",
			want:   "http-alt",
		},
		{
			name:   "unrecognized banner falls back to port",
			port:   25,
			banner: "hello world",
			want:   "smtp",
		},
		{
			name:   "unrecognized banner with unknown port",
			port:   12345,
			banner: "hello world",
			want:   "unknown",
		},
		{
			name:   "no banner with unknown port",
			port:   12345,
			banner: "",
			want:   "unknown",
		},
		{
			name:   "redis echoing http probe",
			port:   6379,
			banner: "-ERR unknown command `HEAD`, with args beginning with: `/`, `HTTP/1.0`,",
			want:   "redis",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectService(tc.port, tc.banner); got != tc.want {
				t.Errorf("detectService(%d, %q) = %q, want %q", tc.port, tc.banner, got, tc.want)
			}
		})
	}
}

func TestFetchBanner(t *testing.T) {
	t.Run("passive banner is read directly", func(t *testing.T) {
		addr, _ := startTestTCPServer(t, func(conn net.Conn) {
			_, _ = conn.Write([]byte("SSH-2.0-OpenSSH_9.0\r\n"))
		})
		conn := dialTestTCPServer(t, addr)

		got := fetchBanner(conn, time.Second)
		if got != "SSH-2.0-OpenSSH_9.0" {
			t.Errorf("fetchBanner() = %q, want %q", got, "SSH-2.0-OpenSSH_9.0")
		}
	})

	t.Run("passive banner is sanitized", func(t *testing.T) {
		addr, _ := startTestTCPServer(t, func(conn net.Conn) {
			_, _ = conn.Write([]byte("\x00SSH\tBanner\r\nsecond line\r\n"))
		})
		conn := dialTestTCPServer(t, addr)

		got := fetchBanner(conn, time.Second)
		if got != "SSH Banner" {
			t.Errorf("fetchBanner() = %q, want %q", got, "SSH Banner")
		}
	})

	t.Run("active probe on read timeout", func(t *testing.T) {
		addr, _ := startTestTCPServer(t, func(conn net.Conn) {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 128)
			n, err := conn.Read(buf)
			if err != nil {
				t.Errorf("server read probe request failed: %v", err)
				return
			}
			if !strings.HasPrefix(string(buf[:n]), "HEAD / HTTP/1.0") {
				t.Errorf("unexpected probe request %q", string(buf[:n]))
			}
			_, _ = conn.Write([]byte("HTTP/1.0 200 OK\r\nContent-Length: 0\r\n\r\n"))
		})
		conn := dialTestTCPServer(t, addr)

		got := fetchBanner(conn, 150*time.Millisecond)
		if got != "HTTP/1.0 200 OK" {
			t.Errorf("fetchBanner() = %q, want %q", got, "HTTP/1.0 200 OK")
		}
	})

	t.Run("silent server returns empty banner", func(t *testing.T) {
		addr, _ := startTestTCPServer(t, func(conn net.Conn) {
			_, _ = io.Copy(io.Discard, conn)
		})
		conn := dialTestTCPServer(t, addr)

		got := fetchBanner(conn, 100*time.Millisecond)
		if got != "" {
			t.Errorf("fetchBanner() = %q, want empty", got)
		}
	})

	t.Run("server closes immediately returns empty banner", func(t *testing.T) {
		addr, _ := startTestTCPServer(t, func(conn net.Conn) {
			// 什么都不发，handler 返回后 defer conn.Close() 关闭连接
		})
		conn := dialTestTCPServer(t, addr)

		got := fetchBanner(conn, 150*time.Millisecond)
		if got != "" {
			t.Errorf("fetchBanner() = %q, want empty", got)
		}
	})

	t.Run("server closes after receiving probe returns empty banner", func(t *testing.T) {
		addr, _ := startTestTCPServer(t, func(conn net.Conn) {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 128)
			_, _ = conn.Read(buf)
			// 收到探针后不回复直接关闭
		})
		conn := dialTestTCPServer(t, addr)

		got := fetchBanner(conn, 100*time.Millisecond)
		if got != "" {
			t.Errorf("fetchBanner() = %q, want empty", got)
		}
	})
}

func TestScanPort(t *testing.T) {
	t.Run("open port returns result without banner", func(t *testing.T) {
		_, port := startTestTCPServer(t, func(conn net.Conn) {
			_, _ = io.Copy(io.Discard, conn)
		})

		res, ok := scanPort(context.Background(), "127.0.0.1", port, time.Second, false)
		if !ok {
			t.Fatalf("scanPort(127.0.0.1:%d) returned ok=false, want true", port)
		}
		if res.IP != "127.0.0.1" || res.Port != port {
			t.Errorf("scanPort result addr = %s:%d, want 127.0.0.1:%d", res.IP, res.Port, port)
		}
		if res.Banner != "" {
			t.Errorf("scanPort Banner = %q, want empty when grabBanner=false", res.Banner)
		}
		if want := detectService(port, ""); res.Service != want {
			t.Errorf("scanPort Service = %q, want %q", res.Service, want)
		}
	})

	t.Run("open port grabs ssh banner and detects service", func(t *testing.T) {
		_, port := startTestTCPServer(t, func(conn net.Conn) {
			_, _ = conn.Write([]byte("SSH-2.0-OpenSSH_9.0\r\n"))
		})

		res, ok := scanPort(context.Background(), "127.0.0.1", port, time.Second, true)
		if !ok {
			t.Fatalf("scanPort(127.0.0.1:%d) returned ok=false, want true", port)
		}
		if res.Banner != "SSH-2.0-OpenSSH_9.0" {
			t.Errorf("scanPort Banner = %q, want %q", res.Banner, "SSH-2.0-OpenSSH_9.0")
		}
		if res.Service != "ssh" {
			t.Errorf("scanPort Service = %q, want %q", res.Service, "ssh")
		}
	})

	t.Run("open port probes http service when server waits for request", func(t *testing.T) {
		_, port := startTestTCPServer(t, func(conn net.Conn) {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 128)
			if _, err := conn.Read(buf); err != nil {
				t.Errorf("server read probe request failed: %v", err)
				return
			}
			_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"))
		})

		res, ok := scanPort(context.Background(), "127.0.0.1", port, 150*time.Millisecond, true)
		if !ok {
			t.Fatalf("scanPort(127.0.0.1:%d) returned ok=false, want true", port)
		}
		if res.Banner != "HTTP/1.1 200 OK" {
			t.Errorf("scanPort Banner = %q, want %q", res.Banner, "HTTP/1.1 200 OK")
		}
		if res.Service != "http" {
			t.Errorf("scanPort Service = %q, want %q", res.Service, "http")
		}
	})

	t.Run("grabBanner false skips banner reading", func(t *testing.T) {
		_, port := startTestTCPServer(t, func(conn net.Conn) {
			_, _ = conn.Write([]byte("SSH-2.0-OpenSSH_9.0\r\n"))
			_, _ = io.Copy(io.Discard, conn)
		})

		res, ok := scanPort(context.Background(), "127.0.0.1", port, time.Second, false)
		if !ok {
			t.Fatalf("scanPort(127.0.0.1:%d) returned ok=false, want true", port)
		}
		if res.Banner != "" {
			t.Errorf("scanPort Banner = %q, want empty when grabBanner=false", res.Banner)
		}
		if want := detectService(port, ""); res.Service != want {
			t.Errorf("scanPort Service = %q, want %q", res.Service, want)
		}
	})

	t.Run("closed port returns false", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen failed: %v", err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()

		res, ok := scanPort(context.Background(), "127.0.0.1", port, time.Second, false)
		if ok {
			t.Errorf("scanPort(127.0.0.1:%d) on closed port returned ok=true, res=%+v", port, res)
		}
		if res != (Result{}) {
			t.Errorf("scanPort on closed port returned non-zero result %+v", res)
		}
	})

	t.Run("canceled context returns false", func(t *testing.T) {
		_, port := startTestTCPServer(t, func(conn net.Conn) {
			_, _ = io.Copy(io.Discard, conn)
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		if _, ok := scanPort(ctx, "127.0.0.1", port, time.Second, false); ok {
			t.Errorf("scanPort with canceled context returned ok=true, want false")
		}
	})
}
