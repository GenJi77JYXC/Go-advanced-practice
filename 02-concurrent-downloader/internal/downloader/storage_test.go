package downloader

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSaveAndLoadMeta(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "app.zip")
	partPath := target + ".part"
	metaPath := MetaPath(target)

	const totalSize int64 = 100
	const rawURL = "https://example.com/app.zip"

	// 创建 100 字节的 .part 文件
	if err := os.WriteFile(partPath, make([]byte, totalSize), 0644); err != nil {
		t.Fatalf("WriteFile part failed: %v", err)
	}

	chunks := []Chunk{
		{Index: 0, Start: 0, End: 49, Written: 50},
		{Index: 1, Start: 50, End: 99, Written: 12},
	}

	if err := SaveMeta(metaPath, rawURL, totalSize, chunks); err != nil {
		t.Fatalf("SaveMeta failed: %v", err)
	}

	// 1. 正常加载成功
	meta, ok := LoadMeta(metaPath, partPath, rawURL, totalSize)
	if !ok {
		t.Fatalf("LoadMeta() = false, want true")
	}
	if len(meta.Chunks) != 2 || meta.Chunks[0].Written != 50 || meta.Chunks[1].Written != 12 {
		t.Errorf("unexpected loaded chunks: %+v", meta.Chunks)
	}

	// 2. URL 不匹配 -> 拒绝续传
	if _, ok := LoadMeta(metaPath, partPath, "https://example.com/other.zip", totalSize); ok {
		t.Errorf("expected LoadMeta to fail on URL mismatch")
	}

	// 3. 文件大小变化 -> 拒绝续传
	if _, ok := LoadMeta(metaPath, partPath, rawURL, 200); ok {
		t.Errorf("expected LoadMeta to fail on totalSize mismatch")
	}

	// 4. 分片 Written 越界 -> 拒绝续传
	badChunks := []Chunk{
		{Index: 0, Start: 0, End: 49, Written: 999},
		{Index: 1, Start: 50, End: 99, Written: 0},
	}
	_ = SaveMeta(metaPath, rawURL, totalSize, badChunks)
	if _, ok := LoadMeta(metaPath, partPath, rawURL, totalSize); ok {
		t.Errorf("expected LoadMeta to fail on out-of-range Written")
	}

	// 5. .part 文件缺失 -> 拒绝续传
	_ = SaveMeta(metaPath, rawURL, totalSize, chunks)
	_ = os.Remove(partPath)
	if _, ok := LoadMeta(metaPath, partPath, rawURL, totalSize); ok {
		t.Errorf("expected LoadMeta to fail when .part file is missing")
	}
}

func TestDownload_ResumeAfterFailure(t *testing.T) {
	origin := makeTestPayload(128 * 1024) // 128KB，分成 2 片各 64KB
	modTime := time.Now().Add(-time.Hour)

	var allowSecondChunk atomic.Bool
	var phase2GetCalls atomic.Int32
	var countingPhase2 atomic.Bool

	// 分片 0 的响应体写完后才通知。否则分片 1 立刻返回 500 会让 errgroup
	// 抢先取消整个组，分片 0 一个字节都下不到，第 2 阶段理应重下两片。
	chunk0Served := make(chan struct{})
	var chunk0Once sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && countingPhase2.Load() {
			phase2GetCalls.Add(1)
		}
		rangeHeader := r.Header.Get("Range")
		isChunk0 := strings.HasPrefix(rangeHeader, "bytes=0-")
		isChunk1 := strings.HasPrefix(rangeHeader, "bytes=65536-")

		// 第 1 阶段故意拦截第 2 片 (bytes=65536-)，但必须先等第 1 片下完
		if r.Method == http.MethodGet && isChunk1 && !allowSecondChunk.Load() {
			select {
			case <-chunk0Served:
			case <-time.After(3 * time.Second):
				t.Errorf("chunk 0 was never served before chunk 1 failed")
			}
			// 服务端写完响应后，客户端还要把 64KB 读出来落到文件里，
			// 留一点余量再让取消发生，保证 meta 记录的是完整分片
			time.Sleep(100 * time.Millisecond)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		http.ServeContent(w, r, "resume.bin", modTime, bytes.NewReader(origin))

		if r.Method == http.MethodGet && isChunk0 {
			chunk0Once.Do(func() { close(chunk0Served) })
		}
	}))
	t.Cleanup(srv.Close)

	outPath := filepath.Join(t.TempDir(), "resume.bin")
	cfg := Config{
		URL:         srv.URL + "/resume.bin",
		Output:      outPath,
		Concurrency: 2,
		MaxRetries:  0,
	}

	// 第 1 阶段：分片 0 成功，分片 1 失败，应保留 .part 和 .meta.json
	if err := Download(context.Background(), srv.Client(), cfg, nil); err == nil {
		t.Fatalf("phase 1 expected error, got nil")
	}
	if _, err := os.Stat(MetaPath(outPath)); err != nil {
		t.Fatalf("expected .meta.json to exist after interruption, err = %v", err)
	}

	// 第 2 阶段：服务端恢复正常，重新调用 Download 续传
	allowSecondChunk.Store(true)
	countingPhase2.Store(true)

	var firstReported int64 = -1
	err := Download(context.Background(), srv.Client(), cfg, func(downloaded, total int64) {
		if firstReported == -1 {
			firstReported = downloaded
		}
	})
	if err != nil {
		t.Fatalf("phase 2 resume Download() failed: %v", err)
	}

	// 验证分片 0 没有重复下载，只发起了 1 次分片 1 的 GET 请求
	if got := phase2GetCalls.Load(); got != 1 {
		t.Errorf("phase 2 GET requests = %d, want 1 (chunk 0 should be skipped)", got)
	}
	if firstReported < 64*1024 {
		t.Errorf("expected resumed progress to start >= 64KB, got %d", firstReported)
	}

	// 验证合并后的完整字节一致，且临时文件全部清理
	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !bytes.Equal(gotBytes, origin) {
		t.Fatalf("resumed content mismatch")
	}
	if _, err := os.Stat(outPath + ".part"); !os.IsNotExist(err) {
		t.Errorf("expected .part to be cleaned up")
	}
	if _, err := os.Stat(MetaPath(outPath)); !os.IsNotExist(err) {
		t.Errorf("expected .meta.json to be cleaned up")
	}
}
