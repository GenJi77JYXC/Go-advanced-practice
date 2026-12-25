package scanner

import "time"

type Config struct {
	Targets     []string      // 解析后的 IP 列表
	Ports       []int         // 解析后的端口列表
	Concurrency int           // Worker 数量（如 100~500）
	Timeout     time.Duration // 单次建连 & 读取超时（如 1s）
	GrabBanner  bool          // 是否抓取服务 Banner
}

type Task struct {
	IP   string
	Port int
}

type Result struct {
	IP      string
	Port    int
	Service string // 识别出的服务名，如 "ssh", "http", "unknown"
	Banner  string // 读到的原始欢迎信息摘要
}
