package downloader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// newProbeTestServer 启动一个本地 httptest 服务端，测试结束时自动关闭。
func newProbeTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func TestParseContentRangeTotal(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  int64
	}{
		// 正常场景
		{
			name:  "standard content range",
			input: "bytes 0-0/1250602",
			want:  1250602,
		},
		{
			name:  "full chunk range",
			input: "bytes 0-99/1024",
			want:  1024,
		},
		{
			name:  "trims spaces around total",
			input: "bytes 0-0/ 500 ",
			want:  500,
		},
		{
			name:  "zero total is valid",
			input: "bytes 0-0/0",
			want:  0,
		},
		{
			name:  "large total",
			input: "bytes 0-0/5368709120",
			want:  5368709120,
		},

		// 非法输入均返回 -1
		{
			name:  "empty string",
			input: "",
			want:  -1,
		},
		{
			name:  "missing slash",
			input: "bytes 0-0",
			want:  -1,
		},
		{
			name:  "unknown total with asterisk",
			input: "bytes 100-199/*",
			want:  -1,
		},
		{
			name:  "negative total",
			input: "bytes 0-0/-5",
			want:  -1,
		},
		{
			name:  "non numeric total",
			input: "bytes 0-0/abc",
			want:  -1,
		},
		{
			name:  "float total",
			input: "bytes 0-0/12.5",
			want:  -1,
		},
		{
			name:  "overflow total",
			input: "bytes 0-0/99999999999999999999999",
			want:  -1,
		},
		{
			name:  "lone plus sign",
			input: "bytes 0-0/+",
			want:  -1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseContentRangeTotal(tc.input); got != tc.want {
				t.Errorf("parseContentRangeTotal(%q) = %d, want %d", tc.input, got, tc.want)
			}
		})
	}
}

func TestSanitizeFilename(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		// 空值与空白
		{
			name:  "empty input",
			input: "",
			want:  "",
		},
		{
			name:  "whitespace only",
			input: "   \t\n ",
			want:  "",
		},

		// 正常文件名
		{
			name:  "plain filename",
			input: "report.pdf",
			want:  "report.pdf",
		},
		{
			name:  "trims surrounding whitespace",
			input: "  report.pdf  ",
			want:  "report.pdf",
		},
		{
			name:  "keeps inner spaces",
			input: "my report (final).pdf",
			want:  "my report (final).pdf",
		},
		{
			name:  "keeps unicode",
			input: "报告 2026.pdf",
			want:  "报告 2026.pdf",
		},

		// 剥离目录前缀
		{
			name:  "nested unix path",
			input: "/var/tmp/a/b/file.zip",
			want:  "file.zip",
		},
		{
			name:  "relative traversal path",
			input: "../../etc/passwd",
			want:  "passwd",
		},
		{
			name:  "repeated slashes",
			input: "a//b//c.txt",
			want:  "c.txt",
		},
		{
			name:  "windows absolute path",
			input: `C:\Users\demo\Downloads\setup.exe`,
			want:  "setup.exe",
		},
		{
			name:  "windows traversal path",
			input: `..\..\evil.exe`,
			want:  "evil.exe",
		},
		{
			name:  "mixed separators",
			input: `a\b/c\d.txt`,
			want:  "d.txt",
		},

		// 目录本身不构成合法文件名
		{
			name:  "single dot",
			input: ".",
			want:  "",
		},
		{
			name:  "double dot",
			input: "..",
			want:  "",
		},
		{
			name:  "slash only",
			input: "/",
			want:  "",
		},
		{
			name:  "backslash only",
			input: `\`,
			want:  "",
		},
		{
			name:  "traversal ending in double dot",
			input: "a/b/..",
			want:  "",
		},
		{
			name:  "trailing dot segment is rejected",
			input: "a/b/.",
			want:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeFilename(tc.input); got != tc.want {
				t.Errorf("sanitizeFilename(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestResolveFilename(t *testing.T) {
	tests := []struct {
		name               string
		contentDisposition string
		urlPath            string
		nilRequest         bool
		nilURL             bool
		want               string
	}{
		// 优先级 1：Content-Disposition
		{
			name:               "content disposition preferred over url path",
			contentDisposition: `attachment; filename="report.pdf"`,
			urlPath:            "/other/name.bin",
			want:               "report.pdf",
		},
		{
			name:               "content disposition filename with spaces",
			contentDisposition: `attachment; filename="my report.pdf"`,
			want:               "my report.pdf",
		},
		{
			name:               "content disposition rfc2231 utf8 filename",
			contentDisposition: `attachment; filename*=UTF-8''%E6%8A%A5%E5%91%8A.pdf`,
			want:               "报告.pdf",
		},
		{
			name:               "content disposition strips directory traversal",
			contentDisposition: `attachment; filename="../../etc/passwd"`,
			urlPath:            "/fallback.txt",
			want:               "passwd",
		},
		{
			name:               "content disposition strips windows path",
			contentDisposition: `attachment; filename="..\..\evil.exe"`,
			want:               "evil.exe",
		},

		// 优先级 2：URL 路径
		{
			name:               "malformed content disposition falls back to url",
			contentDisposition: `attachment; filename="unterminated`,
			urlPath:            "/files/data.tar.gz",
			want:               "data.tar.gz",
		},
		{
			name:               "content disposition without filename falls back to url",
			contentDisposition: `attachment; size=1024`,
			urlPath:            "/files/archive.zip",
			want:               "archive.zip",
		},
		{
			name:               "blank content disposition filename falls back to url",
			contentDisposition: `attachment; filename="   "`,
			urlPath:            "/files/note.md",
			want:               "note.md",
		},
		{
			name:               "invalid content disposition filename falls back to url",
			contentDisposition: `attachment; filename=".."`,
			urlPath:            "/real.txt",
			want:               "real.txt",
		},
		{
			name:    "nested url path",
			urlPath: "/a/b/c/file.zip",
			want:    "file.zip",
		},
		{
			name:    "url path with unicode",
			urlPath: "/下载/报告 2026.pdf",
			want:    "报告 2026.pdf",
		},

		// 优先级 3：兜底
		{
			name:    "no disposition and root path",
			urlPath: "/",
			want:    "download.bin",
		},
		{
			name:    "no disposition and empty path",
			urlPath: "",
			want:    "download.bin",
		},
		{
			name:    "url path is dot dot",
			urlPath: "/..",
			want:    "download.bin",
		},
		{
			name:       "nil request",
			nilRequest: true,
			want:       "download.bin",
		},
		{
			name:   "nil url",
			nilURL: true,
			want:   "download.bin",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{Header: http.Header{}}
			if tc.contentDisposition != "" {
				resp.Header.Set("Content-Disposition", tc.contentDisposition)
			}
			if !tc.nilRequest {
				resp.Request = &http.Request{}
				if !tc.nilURL {
					resp.Request.URL = &url.URL{Path: tc.urlPath}
				}
			}

			if got := resolveFilename(resp); got != tc.want {
				t.Errorf("resolveFilename() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProbe(t *testing.T) {
	t.Run("empty url returns error", func(t *testing.T) {
		_, err := Probe(context.Background(), http.DefaultClient, "")
		if err == nil || !strings.Contains(err.Error(), "url is empty") {
			t.Errorf("Probe(empty url) err = %v, want error containing %q", err, "url is empty")
		}
	})

	t.Run("whitespace url returns error", func(t *testing.T) {
		_, err := Probe(context.Background(), http.DefaultClient, "   \t ")
		if err == nil || !strings.Contains(err.Error(), "url is empty") {
			t.Errorf("Probe(whitespace url) err = %v, want error containing %q", err, "url is empty")
		}
	})

	t.Run("invalid url returns error", func(t *testing.T) {
		_, err := Probe(context.Background(), http.DefaultClient, "://bad-url")
		if err == nil {
			t.Errorf("Probe(invalid url) err = nil, want error")
		}
	})

	t.Run("nil client falls back to default client", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1024")
			w.Header().Set("Accept-Ranges", "bytes")
		})

		info, err := Probe(context.Background(), nil, srv.URL+"/file.bin")
		if err != nil {
			t.Fatalf("Probe() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: 1024, SupportRange: true, Filename: "file.bin"}
		if info != want {
			t.Errorf("Probe() = %+v, want %+v", info, want)
		}
	})

	t.Run("head success returns info without fallback", func(t *testing.T) {
		var calls atomic.Int32
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != http.MethodHead {
				t.Errorf("method = %s, want HEAD", r.Method)
			}
			w.Header().Set("Content-Disposition", `attachment; filename="archive.zip"`)
			w.Header().Set("Content-Length", "2048")
			w.Header().Set("Accept-Ranges", "bytes")
		})

		info, err := Probe(context.Background(), srv.Client(), srv.URL+"/ignored.bin")
		if err != nil {
			t.Fatalf("Probe() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: 2048, SupportRange: true, Filename: "archive.zip"}
		if info != want {
			t.Errorf("Probe() = %+v, want %+v", info, want)
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("request count = %d, want 1", got)
		}
	})

	// HEAD 被 405/403/501 拒绝时，兜底发 Range GET
	for _, status := range []int{http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		t.Run(fmt.Sprintf("head %d falls back to range get", status), func(t *testing.T) {
			var headCalls, getCalls atomic.Int32
			srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodHead:
					headCalls.Add(1)
					w.WriteHeader(status)
				case http.MethodGet:
					getCalls.Add(1)
					if got := r.Header.Get("Range"); got != "bytes=0-0" {
						t.Errorf("Range header = %q, want %q", got, "bytes=0-0")
					}
					w.Header().Set("Content-Range", "bytes 0-0/5000")
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write([]byte("x"))
				default:
					t.Errorf("unexpected method %s", r.Method)
				}
			})

			info, err := Probe(context.Background(), srv.Client(), srv.URL+"/downloads/file.bin")
			if err != nil {
				t.Fatalf("Probe() err = %v, want nil", err)
			}
			want := FileInfo{TotalSize: 5000, SupportRange: true, Filename: "file.bin"}
			if info != want {
				t.Errorf("Probe() = %+v, want %+v", info, want)
			}
			if headCalls.Load() != 1 || getCalls.Load() != 1 {
				t.Errorf("headCalls = %d, getCalls = %d, want 1, 1", headCalls.Load(), getCalls.Load())
			}
		})
	}

	t.Run("head success without accept ranges", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "4096")
		})

		info, err := Probe(context.Background(), srv.Client(), srv.URL+"/file.bin")
		if err != nil {
			t.Fatalf("Probe() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: 4096, SupportRange: false, Filename: "file.bin"}
		if info != want {
			t.Errorf("Probe() = %+v, want %+v", info, want)
		}
	})

	t.Run("head 404 returns error without fallback", func(t *testing.T) {
		var getCalls atomic.Int32
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				getCalls.Add(1)
			}
			w.WriteHeader(http.StatusNotFound)
		})

		info, err := Probe(context.Background(), srv.Client(), srv.URL+"/missing.bin")
		if err == nil || !strings.Contains(err.Error(), "head request failed with status: 404") {
			t.Errorf("Probe() err = %v, want error containing %q", err, "head request failed with status: 404")
		}
		if info != (FileInfo{}) {
			t.Errorf("Probe() info = %+v, want zero value", info)
		}
		if got := getCalls.Load(); got != 0 {
			t.Errorf("GET fallback was called %d times, want 0", got)
		}
	})

	t.Run("fallback range get returns 200 without range support", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			_, _ = w.Write([]byte("hello world"))
		})

		info, err := Probe(context.Background(), srv.Client(), srv.URL+"/plain.txt")
		if err != nil {
			t.Fatalf("Probe() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: 11, SupportRange: false, Filename: "plain.txt"}
		if info != want {
			t.Errorf("Probe() = %+v, want %+v", info, want)
		}
	})

	t.Run("fallback range get fails with status error", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		})

		info, err := Probe(context.Background(), srv.Client(), srv.URL+"/file.bin")
		if err == nil || !strings.Contains(err.Error(), "range get failed with status: 500") {
			t.Errorf("Probe() err = %v, want error containing %q", err, "range get failed with status: 500")
		}
		if info != (FileInfo{}) {
			t.Errorf("Probe() info = %+v, want zero value", info)
		}
	})

	t.Run("fallback range get 206 with unknown total size", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			// 返回 206 但不带 Content-Range，总大小记为 -1
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("x"))
		})

		info, err := Probe(context.Background(), srv.Client(), srv.URL+"/file.bin")
		if err != nil {
			t.Fatalf("Probe() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: -1, SupportRange: false, Filename: "file.bin"}
		if info != want {
			t.Errorf("Probe() = %+v, want %+v", info, want)
		}
	})

	t.Run("redirect resolves filename from final url", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/files/final-report.pdf", http.StatusFound)
		})
		mux.HandleFunc("/files/final-report.pdf", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "777")
			w.Header().Set("Accept-Ranges", "bytes")
		})
		srv := newProbeTestServer(t, mux.ServeHTTP)

		info, err := Probe(context.Background(), srv.Client(), srv.URL+"/start")
		if err != nil {
			t.Fatalf("Probe() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: 777, SupportRange: true, Filename: "final-report.pdf"}
		if info != want {
			t.Errorf("Probe() = %+v, want %+v", info, want)
		}
	})

	t.Run("canceled context returns error", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		info, err := Probe(ctx, srv.Client(), srv.URL+"/file.bin")
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Probe() err = %v, want context.Canceled", err)
		}
		if info != (FileInfo{}) {
			t.Errorf("Probe() info = %+v, want zero value", info)
		}
	})
}

func TestProbeByHead(t *testing.T) {
	tests := []struct {
		name          string
		contentLength string
		acceptRanges  string
		wantSize      int64
		wantRange     bool
	}{
		{
			name:          "bytes accept ranges enables range support",
			contentLength: "2048",
			acceptRanges:  "bytes",
			wantSize:      2048,
			wantRange:     true,
		},
		{
			name:          "mixed case accept ranges is case insensitive",
			contentLength: "2048",
			acceptRanges:  "Bytes",
			wantSize:      2048,
			wantRange:     true,
		},
		{
			name:          "uppercase accept ranges is case insensitive",
			contentLength: "2048",
			acceptRanges:  "BYTES",
			wantSize:      2048,
			wantRange:     true,
		},
		{
			name:          "missing accept ranges header",
			contentLength: "2048",
			wantSize:      2048,
			wantRange:     false,
		},
		{
			name:          "accept ranges none",
			contentLength: "2048",
			acceptRanges:  "none",
			wantSize:      2048,
			wantRange:     false,
		},
		{
			name:          "zero content length disables range support",
			contentLength: "0",
			acceptRanges:  "bytes",
			wantSize:      0,
			wantRange:     false,
		},
		{
			name:          "unknown content length stays -1",
			contentLength: "",
			acceptRanges:  "bytes",
			wantSize:      -1,
			wantRange:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.contentLength != "" {
					w.Header().Set("Content-Length", tc.contentLength)
				}
				if tc.acceptRanges != "" {
					w.Header().Set("Accept-Ranges", tc.acceptRanges)
				}
			})

			info, needFallback, err := probeByHead(context.Background(), srv.Client(), srv.URL+"/file.bin")
			if err != nil || needFallback {
				t.Fatalf("probeByHead() err = %v, needFallback = %v, want nil, false", err, needFallback)
			}
			if info.TotalSize != tc.wantSize {
				t.Errorf("TotalSize = %d, want %d", info.TotalSize, tc.wantSize)
			}
			if info.SupportRange != tc.wantRange {
				t.Errorf("SupportRange = %v, want %v", info.SupportRange, tc.wantRange)
			}
			if info.Filename != "file.bin" {
				t.Errorf("Filename = %q, want %q", info.Filename, "file.bin")
			}
		})
	}

	t.Run("rejected head requests signal fallback", func(t *testing.T) {
		for _, status := range []int{http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotImplemented} {
			t.Run(fmt.Sprintf("status %d", status), func(t *testing.T) {
				srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
				})

				info, needFallback, err := probeByHead(context.Background(), srv.Client(), srv.URL+"/file.bin")
				if err != nil {
					t.Fatalf("probeByHead() err = %v, want nil", err)
				}
				if !needFallback {
					t.Errorf("needFallback = false, want true")
				}
				if info != (FileInfo{}) {
					t.Errorf("info = %+v, want zero value", info)
				}
			})
		}
	})

	t.Run("non 2xx status returns error", func(t *testing.T) {
		for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError, http.StatusBadGateway} {
			t.Run(fmt.Sprintf("status %d", status), func(t *testing.T) {
				srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
				})

				info, needFallback, err := probeByHead(context.Background(), srv.Client(), srv.URL+"/file.bin")
				wantErr := fmt.Sprintf("head request failed with status: %d", status)
				if err == nil || !strings.Contains(err.Error(), wantErr) {
					t.Errorf("probeByHead() err = %v, want error containing %q", err, wantErr)
				}
				if needFallback {
					t.Errorf("needFallback = true, want false")
				}
				if info != (FileInfo{}) {
					t.Errorf("info = %+v, want zero value", info)
				}
			})
		}
	})

	t.Run("invalid url returns error", func(t *testing.T) {
		_, needFallback, err := probeByHead(context.Background(), http.DefaultClient, "://bad-url")
		if err == nil {
			t.Errorf("probeByHead() err = nil, want error")
		}
		if needFallback {
			t.Errorf("needFallback = true, want false")
		}
	})

	t.Run("network error returns error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		rawURL := srv.URL + "/file.bin"
		srv.Close()

		_, needFallback, err := probeByHead(context.Background(), http.DefaultClient, rawURL)
		if err == nil {
			t.Errorf("probeByHead() err = nil, want network error")
		}
		if needFallback {
			t.Errorf("needFallback = true, want false")
		}
	})
}

func TestProbeByRangeGet(t *testing.T) {
	t.Run("206 with valid content range", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("method = %s, want GET", r.Method)
			}
			if got := r.Header.Get("Range"); got != "bytes=0-0" {
				t.Errorf("Range header = %q, want %q", got, "bytes=0-0")
			}
			w.Header().Set("Content-Range", "bytes 0-0/8192")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("x"))
		})

		info, err := probeByRangeGet(context.Background(), srv.Client(), srv.URL+"/files/doc.bin")
		if err != nil {
			t.Fatalf("probeByRangeGet() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: 8192, SupportRange: true, Filename: "doc.bin"}
		if info != want {
			t.Errorf("probeByRangeGet() = %+v, want %+v", info, want)
		}
	})

	t.Run("206 with asterisk total", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Range", "bytes 0-0/*")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("x"))
		})

		info, err := probeByRangeGet(context.Background(), srv.Client(), srv.URL+"/file.bin")
		if err != nil {
			t.Fatalf("probeByRangeGet() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: -1, SupportRange: false, Filename: "file.bin"}
		if info != want {
			t.Errorf("probeByRangeGet() = %+v, want %+v", info, want)
		}
	})

	t.Run("206 without content range header", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("x"))
		})

		info, err := probeByRangeGet(context.Background(), srv.Client(), srv.URL+"/file.bin")
		if err != nil {
			t.Fatalf("probeByRangeGet() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: -1, SupportRange: false, Filename: "file.bin"}
		if info != want {
			t.Errorf("probeByRangeGet() = %+v, want %+v", info, want)
		}
	})

	t.Run("206 with zero total size disables range support", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Range", "bytes 0-0/0")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("x"))
		})

		info, err := probeByRangeGet(context.Background(), srv.Client(), srv.URL+"/file.bin")
		if err != nil {
			t.Fatalf("probeByRangeGet() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: 0, SupportRange: false, Filename: "file.bin"}
		if info != want {
			t.Errorf("probeByRangeGet() = %+v, want %+v", info, want)
		}
	})

	t.Run("200 response means range is ignored", func(t *testing.T) {
		srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("0123456789"))
		})

		info, err := probeByRangeGet(context.Background(), srv.Client(), srv.URL+"/plain.bin")
		if err != nil {
			t.Fatalf("probeByRangeGet() err = %v, want nil", err)
		}
		want := FileInfo{TotalSize: 10, SupportRange: false, Filename: "plain.bin"}
		if info != want {
			t.Errorf("probeByRangeGet() = %+v, want %+v", info, want)
		}
	})

	t.Run("unexpected status returns error", func(t *testing.T) {
		for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusRequestedRangeNotSatisfiable, http.StatusInternalServerError} {
			t.Run(fmt.Sprintf("status %d", status), func(t *testing.T) {
				srv := newProbeTestServer(t, func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
				})

				info, err := probeByRangeGet(context.Background(), srv.Client(), srv.URL+"/file.bin")
				wantErr := fmt.Sprintf("range get failed with status: %d", status)
				if err == nil || !strings.Contains(err.Error(), wantErr) {
					t.Errorf("probeByRangeGet() err = %v, want error containing %q", err, wantErr)
				}
				if info != (FileInfo{}) {
					t.Errorf("probeByRangeGet() info = %+v, want zero value", info)
				}
			})
		}
	})

	t.Run("invalid url returns error", func(t *testing.T) {
		_, err := probeByRangeGet(context.Background(), http.DefaultClient, "://bad-url")
		if err == nil {
			t.Errorf("probeByRangeGet() err = nil, want error")
		}
	})

	t.Run("network error returns error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		rawURL := srv.URL + "/file.bin"
		srv.Close()

		_, err := probeByRangeGet(context.Background(), http.DefaultClient, rawURL)
		if err == nil {
			t.Errorf("probeByRangeGet() err = nil, want network error")
		}
	})
}
