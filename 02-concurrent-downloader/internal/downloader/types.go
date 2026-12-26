// Package downloader implements concurrent HTTP file downloads.
package downloader

import "time"

type Config struct {
	URL         string
	Output      string        // 用户指定的保存路径； 如果为空，就用探测到的文件名
	Concurrency int           // 并发协程数
	Timeout     time.Duration // 单次HTTP请求/探测超时
	MaxRetries  int           // 单个分片失败后的最大重试次数
}

// probe.go 探测完返回的情报
type FileInfo struct {
	TotalSize    int64  // 文件总大小 如果服务器没有返回长度，记为-1
	SupportRange bool   // 是否支持Range分片下载
	Filename     string // 推断出的安全文件名
}

type Chunk struct {
	Index   int   // 分片索引
	Start   int64 // 起始字节偏移，包含
	End     int64 // 结束字节偏移，包含
	Written int64 // 当前分片已经成功写入磁盘的字节数
}

type FileMeta struct {
	URL       string  `json:"url"`
	TotalSize int64   `json:"total_size"`
	Chunks    []Chunk `json:"chunks"`
}
