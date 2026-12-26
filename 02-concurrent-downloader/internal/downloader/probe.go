package downloader

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

func Probe(ctx context.Context, client *http.Client, rawURL string) (FileInfo, error) {
	// 1. 基础防呆检查
	if strings.TrimSpace(rawURL) == "" {
		return FileInfo{}, errors.New("url is empty")
	}
	if client == nil {
		client = http.DefaultClient // 防止调用方传 nil 进来直接 panic
	}
	// 2. 先试探性发 HEAD 请求
	info, needFallback, err := probeByHead(ctx, client, rawURL)
	if err == nil && !needFallback {
		return info, nil
	}
	// 如果是网络超时、DNS错误、404等明确错误（不需要降级），直接返回
	if err != nil && !needFallback {
		return FileInfo{}, err
	}

	// 3. 如果 HEAD 被拒绝（如 405/403），兜底发 GET (Range: bytes=0-0)
	return probeByRangeGet(ctx, client, rawURL)
}

func probeByHead(ctx context.Context, client *http.Client, rawURL string) (FileInfo, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return FileInfo{}, false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return FileInfo{}, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotImplemented {
		return FileInfo{}, true, nil
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return FileInfo{}, false, fmt.Errorf("head request failed with status: %d", resp.StatusCode)
	}

	totalSize := resp.ContentLength
	supportRange := totalSize > 0 && strings.EqualFold(resp.Header.Get("Accept-Ranges"), "bytes")
	filename := resolveFilename(resp)
	return FileInfo{
		TotalSize:    totalSize,
		SupportRange: supportRange,
		Filename:     filename,
	}, false, nil
}

func probeByRangeGet(ctx context.Context, client *http.Client, rawURL string) (FileInfo, error) {
	supportRange := false
	var totalSize int64
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return FileInfo{}, err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := client.Do(req)
	if err != nil {
		return FileInfo{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent: // 206
		totalSize = parseContentRangeTotal(resp.Header.Get("Content-Range"))
		if totalSize > 0 {
			supportRange = true
		}
	case http.StatusOK: // 200
		totalSize = resp.ContentLength
		supportRange = false
	default:
		return FileInfo{}, fmt.Errorf("range get failed with status: %d", resp.StatusCode)
	}
	return FileInfo{
		TotalSize:    totalSize,
		SupportRange: supportRange,
		Filename:     resolveFilename(resp),
	}, nil
}

func parseContentRangeTotal(contentRange string) int64 {
	// Content-Range: bytes 0-0/1250602
	idx := strings.LastIndex(contentRange, "/")
	if idx == -1 {
		return -1
	}
	totalStr := strings.TrimSpace(contentRange[idx+1:])
	if totalStr == "*" {
		return -1
	}
	n, err := strconv.ParseInt(totalStr, 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n

}

// 单独抽一个纯文件名清洗函数，既给 Content-Disposition 用，也给 URL 用
func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	// 先把可能出现的反斜杠统一转成正斜杠，再用 path.Base（或 filepath.Base）剥掉所有目录前缀
	name = strings.ReplaceAll(name, "\\", "/")
	base := path.Base(name)
	if base == "" || base == "." || base == ".." || base == "/" {
		return ""
	}
	return base
}

func resolveFilename(resp *http.Response) string {
	// 优先级 1：从 Content-Disposition 响应头提取
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if name := sanitizeFilename(params["filename"]); name != "" {
				return name
			}
		}
	}

	// 优先级 2：从最终请求的 URL 路径提取（resp.Request.URL 包含 302 重定向后的真实路径）
	if resp.Request != nil && resp.Request.URL != nil && resp.Request.URL.Path != "" && resp.Request.URL.Path != "/" {
		if name := sanitizeFilename(resp.Request.URL.Path); name != "" {
			return name
		}
	}

	// 优先级 3：兜底
	return "download.bin"
}
