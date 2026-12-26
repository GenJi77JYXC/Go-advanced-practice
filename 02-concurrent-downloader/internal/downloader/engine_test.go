package downloader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// makeTestPayload 生成确定性的伪随机测试数据，任意字节偏移错位都能被 bytes.Equal 抓出来。
func makeTestPayload(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte((i*37 + i/251) & 0xff)
	}
	return data
}

func TestSplitChunks(t *testing.T) {
	tests := []struct {
		name      string
		totalSize int64
		count     int
		want      []Chunk
	}{
		{
			name:      "zero total size returns nil",
			totalSize: 0,
			count:     4,
			want:      nil,
		},
		{
			name:      "negative total size returns nil",
			totalSize: -10,
			count:     4,
			want:      nil,
		},
		{
			name:      "non-positive count defaults to 1",
			totalSize: 10,
			count:     0,
			want: []Chunk{
				{Index: 0, Start: 0, End: 9},
			},
		},
		{
			name:      "remainder goes to last chunk",
			totalSize: 10,
			count:     3,
			want: []Chunk{
				{Index: 0, Start: 0, End: 2},
				{Index: 1, Start: 3, End: 5},
				{Index: 2, Start: 6, End: 9},
			},
		},
		{
			name:      "count capped to totalSize",
			totalSize: 2,
			count:     8,
			want: []Chunk{
				{Index: 0, Start: 0, End: 0},
				{Index: 1, Start: 1, End: 1},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SplitChunks(tc.totalSize, tc.count)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("SplitChunks(%d, %d) = %+v, want %+v", tc.totalSize, tc.count, got, tc.want)
			}
		})
	}
}

func TestDownload_ConcurrentSuccess(t *testing.T) {
	// 故意使用非 32KB 整数倍且无法被并发数整除的大小，测余数分片边界
	origin := makeTestPayload(200*1024 + 137)
	modTime := time.Now().Add(-time.Hour)

	var rangeGetCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
			rangeGetCalls.Add(1)
		}
		http.ServeContent(w, r, "payload.bin", modTime, bytes.NewReader(origin))
	}))
	t.Cleanup(srv.Close)

	outPath := filepath.Join(t.TempDir(), "payload.bin")

	var mu sync.Mutex
	var progressHistory []int64
	var lastTotal int64

	err := Download(context.Background(), srv.Client(), Config{
		URL:         srv.URL + "/payload.bin",
		Output:      outPath,
		Concurrency: 5,
		MaxRetries:  1,
	}, func(downloaded, total int64) {
		mu.Lock()
		defer mu.Unlock()
		progressHistory = append(progressHistory, downloaded)
		lastTotal = total
	})
	if err != nil {
		t.Fatalf("Download() err = %v, want nil", err)
	}

	// 1. 验证确实走了 5 个分片并发
	if got := rangeGetCalls.Load(); got != 5 {
		t.Errorf("range GET calls = %d, want 5", got)
	}

	// 2. 验证下载文件内容与原始字节 100% 一致
	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) failed: %v", outPath, err)
	}
	if !bytes.Equal(gotBytes, origin) {
		t.Fatalf("downloaded content mismatch: got %d bytes, want %d bytes", len(gotBytes), len(origin))
	}

	// 3. 验证 .part 临时文件已被重命名清理
	if _, err := os.Stat(outPath + ".part"); !os.IsNotExist(err) {
		t.Errorf("expected .part temp file to be removed, stat err = %v", err)
	}

	// 4. 验证进度回调单调递增且最终到达 100%
	mu.Lock()
	defer mu.Unlock()
	if len(progressHistory) == 0 {
		t.Fatalf("expected at least 1 progress callback")
	}
	for i := 1; i < len(progressHistory); i++ {
		if progressHistory[i] < progressHistory[i-1] {
			t.Errorf("progress decreased: %d -> %d", progressHistory[i-1], progressHistory[i])
		}
	}
	if last := progressHistory[len(progressHistory)-1]; last != int64(len(origin)) {
		t.Errorf("final downloaded = %d, want %d", last, len(origin))
	}
	if lastTotal != int64(len(origin)) {
		t.Errorf("reported total = %d, want %d", lastTotal, len(origin))
	}
}

func TestDownload_DefaultOutputFilename(t *testing.T) {
	origin := makeTestPayload(4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "auto-name.bin", time.Now(), bytes.NewReader(origin))
	}))
	t.Cleanup(srv.Close)

	// 把当前测试工作目录切到临时目录，防止把文件写进代码仓库
	tmpDir := t.TempDir()
	t.Chdir(tmpDir)

	err := Download(context.Background(), srv.Client(), Config{
		URL:         srv.URL + "/releases/auto-name.bin",
		Concurrency: 2,
	}, nil)
	if err != nil {
		t.Fatalf("Download() err = %v, want nil", err)
	}

	gotBytes, err := os.ReadFile(filepath.Join(tmpDir, "auto-name.bin"))
	if err != nil {
		t.Fatalf("expected file auto-name.bin in temp dir, err = %v", err)
	}
	if !bytes.Equal(gotBytes, origin) {
		t.Errorf("content mismatch")
	}
}

func TestDownload_FallbackSingleStream(t *testing.T) {
	origin := makeTestPayload(80 * 1024) // >32KB，在无 Content-Length 时触发 chunked 未知大小降级

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			// 不返回 Content-Length 也不返回 Accept-Ranges
			w.WriteHeader(http.StatusOK)
			return
		}
		// 分两次写出并 Flush，确保服务端不自动附加 Content-Length
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(origin[:len(origin)/2])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = w.Write(origin[len(origin)/2:])
	}))
	t.Cleanup(srv.Close)

	outPath := filepath.Join(t.TempDir(), "single.bin")
	err := Download(context.Background(), srv.Client(), Config{
		URL:         srv.URL + "/single.bin",
		Output:      outPath,
		Concurrency: 4,
	}, nil)
	if err != nil {
		t.Fatalf("Download() err = %v, want nil", err)
	}

	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !bytes.Equal(gotBytes, origin) {
		t.Errorf("downloaded single-stream content mismatch: got %d bytes, want %d", len(gotBytes), len(origin))
	}
}

func TestDownload_RetryAndTruncatedRecovery(t *testing.T) {
	origin := makeTestPayload(128 * 1024)
	modTime := time.Now().Add(-time.Hour)

	var getCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			http.ServeContent(w, r, "retry.bin", modTime, bytes.NewReader(origin))
			return
		}

		n := getCount.Add(1)
		switch n {
		case 1:
			// 第 1 次分片 GET 故意返回 500，验证错误重试
			w.WriteHeader(http.StatusInternalServerError)
			return
		case 2:
			// 第 2 次分片 GET 故意只写前 1024 字节就提前结束，验证截断校验 + 从断点续写
			rangeVal := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			parts := strings.Split(rangeVal, "-")
			start, _ := strconv.ParseInt(parts[0], 10, 64)
			end, _ := strconv.ParseInt(parts[1], 10, 64)

			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(origin)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(origin[start : start+1024])
			return
		default:
			http.ServeContent(w, r, "retry.bin", modTime, bytes.NewReader(origin))
		}
	}))
	t.Cleanup(srv.Close)

	outPath := filepath.Join(t.TempDir(), "retry.bin")
	err := Download(context.Background(), srv.Client(), Config{
		URL:         srv.URL + "/retry.bin",
		Output:      outPath,
		Concurrency: 2,
		MaxRetries:  3,
	}, nil)
	if err != nil {
		t.Fatalf("Download() with retries err = %v, want nil", err)
	}

	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !bytes.Equal(gotBytes, origin) {
		t.Fatalf("content mismatch after retry/truncation recovery: got %d bytes, want %d", len(gotBytes), len(origin))
	}
	if got := getCount.Load(); got < 4 {
		t.Errorf("expected at least 4 GET calls (2 failed + 2 succeeded), got %d", got)
	}
}

func TestDownload_RetryExhaustedReturnsError(t *testing.T) {
	origin := makeTestPayload(1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(len(origin)))
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	outPath := filepath.Join(t.TempDir(), "fail.bin")
	err := Download(context.Background(), srv.Client(), Config{
		URL:         srv.URL + "/fail.bin",
		Output:      outPath,
		Concurrency: 2,
		MaxRetries:  1,
	}, nil)
	if err == nil {
		t.Fatalf("expected Download() to fail when retries exhausted, got nil")
	}

	// 失败时绝不能生成最终目标文件
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Errorf("expected final file not to exist on failure, stat err = %v", statErr)
	}
}

func TestDownload_ContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "1048576")
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusOK)
			return
		}
		// 阻塞等待客户端取消或超时，保证 srv.Close() 不会卡住
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	outPath := filepath.Join(t.TempDir(), "cancel.bin")
	start := time.Now()
	err := Download(ctx, srv.Client(), Config{
		URL:         srv.URL + "/cancel.bin",
		Output:      outPath,
		Concurrency: 4,
		MaxRetries:  2,
	}, nil)
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Errorf("Download() err = %v, want context cancellation error", err)
	}
	if elapsed > time.Second {
		t.Errorf("Download() took %v to cancel, expected < 1s", elapsed)
	}
}
