package downloader

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

func SplitChunks(totalSize int64, count int) []Chunk {
	if totalSize <= 0 {
		return nil
	}
	if count <= 0 {
		count = 1
	}
	if int64(count) > totalSize {
		count = int(totalSize)
	}
	chunks := make([]Chunk, count)
	partSize := totalSize / int64(count)

	for i := 0; i < count; i++ {
		start := int64(i) * partSize
		end := start + partSize - 1
		if i == count-1 {
			end = totalSize - 1
		}
		chunks[i] = Chunk{
			Index: i,
			Start: start,
			End:   end,
		}
	}
	return chunks
}

func downloadChunk(ctx context.Context, client *http.Client, rawURL string, file *os.File, chunk *Chunk, downloaded *atomic.Int64) error {
	// 1. 计算本次还需下载的起始位置（兼容重试和未来的断点续传）
	start := chunk.Start + atomic.LoadInt64(&chunk.Written)
	if start > chunk.End {
		return nil // 这一片已经下完了
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, chunk.End))

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// 2. 必须校验 206 Partial Content（防止服务器返回 503/200 把错误页面写进文件）
	if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("chunk %d expected 206, got %d", chunk.Index, resp.StatusCode)
	}

	// 3. 固定 32KB 缓冲流式读取 + WriteAt 并发安全写
	buf := make([]byte, 32*1024)
	offset := start
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			written, writeErr := file.WriteAt(buf[:n], offset)
			if writeErr != nil {
				return writeErr
			}
			offset += int64(written)
			atomic.AddInt64(&chunk.Written, int64(written))
			downloaded.Add(int64(written))

		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	writtenTotal := atomic.LoadInt64(&chunk.Written)
	if chunk.Start+writtenTotal != chunk.End+1 {
		return fmt.Errorf("chunk %d truncated: written %d, expected %d",
			chunk.Index, writtenTotal, chunk.End-chunk.Start+1)
	}

	return nil
}

func downloadChunkWithRetry(ctx context.Context, client *http.Client, rawURL string, file *os.File, chunk *Chunk, maxRetries int, downloaded *atomic.Int64) error {
	if maxRetries < 0 {
		maxRetries = 0
	}
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := downloadChunk(ctx, client, rawURL, file, chunk, downloaded); err == nil {
			return nil
		} else {
			lastErr = err
		}

		// 最后一次失败就不用等了，直接退出
		if attempt == maxRetries {
			break
		}
		// 退避等待：必须用 select 监听 ctx.Done()，防止取消时干等
		backoff := time.Duration(attempt+1) * 200 * time.Millisecond
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return lastErr
}

func downloadConcurrent(ctx context.Context, client *http.Client, rawURL string, file *os.File, chunks []Chunk, concurrency, maxRetries int, downloaded *atomic.Int64) error {
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(concurrency)

	for i := range chunks {
		chunk := &chunks[i] // 拿到独立切片元素的指针，每个协程只写自己的那一个元素
		g.Go(func() error {
			return downloadChunkWithRetry(gCtx, client, rawURL, file, chunk, maxRetries, downloaded)
		})
	}
	return g.Wait()
}

func downloadSingle(ctx context.Context, client *http.Client, rawURL string, file *os.File, downloaded *atomic.Int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			written, writeErr := file.Write(buf[:n])
			if writeErr != nil {
				return writeErr
			}
			downloaded.Add(int64(written))
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return nil
}

func Download(ctx context.Context, client *http.Client, cfg Config, onProgress func(downloaded, total int64)) error {
	if client == nil {
		client = http.DefaultClient
	}

	info, err := Probe(ctx, client, cfg.URL)
	if err != nil {
		return err
	}

	targetPath := cfg.Output
	if targetPath == "" {
		targetPath = info.Filename
	}
	partPath := targetPath + ".part"
	metaPath := MetaPath(targetPath)

	concurrency := cfg.Concurrency
	if concurrency <= 0 {
		concurrency = 4
	}
	useConcurrent := info.SupportRange && info.TotalSize > 0 && concurrency > 1

	var (
		file       *os.File
		chunks     []Chunk
		downloaded atomic.Int64
	)

	if useConcurrent {
		if meta, ok := LoadMeta(metaPath, partPath, cfg.URL, info.TotalSize); ok {
			// ✅ 命中有效断点：绝不能带 os.O_TRUNC！沿用上次的 chunks
			file, err = os.OpenFile(partPath, os.O_RDWR, 0644)
			if err != nil {
				return err
			}
			chunks = meta.Chunks
			for i := range chunks {
				downloaded.Add(chunks[i].Written) // 进度条直接从上次的位置起步
			}
		} else {
			// 🆕 全新并发下载：清空重建并保存初始元数据
			file, err = os.OpenFile(partPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0644)
			if err != nil {
				return err
			}
			if truncErr := file.Truncate(info.TotalSize); truncErr != nil {
				_ = file.Close()
				return truncErr
			}
			chunks = SplitChunks(info.TotalSize, concurrency)
			_ = SaveMeta(metaPath, cfg.URL, info.TotalSize, chunks)
		}
	} else {
		// 单线程模式：清理可能残存的旧 meta，干净新建
		_ = os.Remove(metaPath)
		file, err = os.OpenFile(partPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0644)
		if err != nil {
			return err
		}
	}

	// 用 closed 标记控制：出错走 defer 关闭，成功则在 Rename 前显式关闭
	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
	}()

	// 1. 启动定时进度回调（带防泄漏和防并发写竞态保护）
	stopBg := func() {}
	if onProgress != nil || useConcurrent {
		done := make(chan struct{})
		var bgWg sync.WaitGroup
		var stopOnce sync.Once
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			progressTicker := time.NewTicker(200 * time.Millisecond)
			metaTicker := time.NewTicker(1 * time.Second)
			defer progressTicker.Stop()
			defer metaTicker.Stop()
			for {
				select {
				case <-progressTicker.C:
					if onProgress != nil {
						onProgress(downloaded.Load(), info.TotalSize)
					}
				case <-metaTicker.C:
					if useConcurrent {
						_ = SaveMeta(metaPath, cfg.URL, info.TotalSize, chunks)
					}
				case <-done:
					return
				}
			}
		}()
		stopBg = func() {
			stopOnce.Do(func() {
				close(done)
				bgWg.Wait() // 必须等后台协程完全停下来！
			})
		}
		defer stopBg()
	}

	// 2. 执行下载（并发分片 或 单线程降级）
	if useConcurrent {
		err = downloadConcurrent(ctx, client, cfg.URL, file, chunks, concurrency, cfg.MaxRetries, &downloaded)
	} else {
		err = downloadSingle(ctx, client, cfg.URL, file, &downloaded)
	}
	stopBg() // 无论成功失败，立刻停稳后台协程

	if err != nil {
		if useConcurrent {
			_ = SaveMeta(metaPath, cfg.URL, info.TotalSize, chunks) // 记录断点
		}
		return err
	}

	// 3. 补发一次 100% 最终进度
	if onProgress != nil {
		onProgress(downloaded.Load(), info.TotalSize)
	}

	// 4. Windows 关键步骤：必须先关闭文件，再 Rename！
	if err := file.Close(); err != nil {
		return err
	}
	closed = true

	if err := os.Rename(partPath, targetPath); err != nil {
		return err
	}
	_ = os.Remove(metaPath) // 下载彻底完成，清理断点元数据文件
	return nil

}
