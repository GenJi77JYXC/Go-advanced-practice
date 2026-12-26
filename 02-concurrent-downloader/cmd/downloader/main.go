package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/02-concurrent-downloader/internal/downloader"
)

func main() {
	rawURL := flag.String("url", "", "待下载的文件 URL（必填）")
	output := flag.String("o", "", "输出文件路径（默认使用服务端文件名）")
	concurrency := flag.Int("c", 8, "并发协程数")
	retries := flag.Int("retries", 3, "单个分片失败最大重试次数")
	timeout := flag.Duration("timeout", 15*time.Second, "建连与响应头超时时间")
	flag.Parse()

	if strings.TrimSpace(*rawURL) == "" {
		fmt.Fprintln(os.Stderr, "Error: -url is required")
		flag.Usage()
		os.Exit(1)
	}

	// 1. 构造适合大文件长连接下载的 HTTP Client（不设全局 Timeout，只在 Transport 设连接/响应头超时）
	maxIdle := *concurrency * 2
	if maxIdle < 4 {
		maxIdle = 4
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment, // 自动支持系统 HTTP/HTTPS 代理
			DialContext: (&net.Dialer{
				Timeout:   *timeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   *timeout,
			ResponseHeaderTimeout: *timeout,
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   maxIdle,
			IdleConnTimeout:       90 * time.Second,
		},
	}

	// 2. 监听 Ctrl+C，支持随时优雅暂停并保留断点
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 3. 准备实时进度条回调（计算瞬时速率与百分比）
	startTime := time.Now()
	lastTime := startTime
	var lastBytes int64
	initialized := false

	onProgress := func(downloaded, total int64) {
		now := time.Now()
		if !initialized {
			// 如果是断点续传起步，跳过第一瞬间的初始存量避免算出天文数字网速
			lastBytes = downloaded
			lastTime = now
			initialized = true
		}

		dt := now.Sub(lastTime).Seconds()
		var speed float64
		if dt > 0.05 {
			speed = float64(downloaded-lastBytes) / dt
			lastBytes = downloaded
			lastTime = now
		} else if totalElapsed := now.Sub(startTime).Seconds(); totalElapsed > 0 {
			speed = float64(downloaded) / totalElapsed
		}

		if total > 0 {
			pct := float64(downloaded) * 100 / float64(total)
			barWidth := 25
			filled := int(pct / 100 * float64(barWidth))
			if filled > barWidth {
				filled = barWidth
			}
			bar := strings.Repeat("=", filled) + strings.Repeat(" ", barWidth-filled)
			fmt.Printf("\r[%s] %5.1f%%  %s / %s  (%s/s)   ",
				bar, pct, formatBytes(downloaded), formatBytes(total), formatBytes(int64(speed)))
		} else {
			fmt.Printf("\rDownloaded: %s  (%s/s)   ",
				formatBytes(downloaded), formatBytes(int64(speed)))
		}
	}

	// 4. 启动下载
	cfg := downloader.Config{
		URL:         *rawURL,
		Output:      *output,
		Concurrency: *concurrency,
		MaxRetries:  *retries,
	}

	err := downloader.Download(ctx, client, cfg, onProgress)
	fmt.Println() // 下载结束或中断，换行避免覆盖进度条

	if err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Println("[!] Download paused. Progress saved; re-run the same command to resume.")
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "Download failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Done! Total elapsed: %s\n", time.Since(startTime).Round(time.Millisecond))
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}
