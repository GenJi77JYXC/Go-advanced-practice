package scanner

import (
	"bytes"
	"context"
	"net"
	"sort"
	"sync"
)

func Run(ctx context.Context, cfg Config) []Result {
	totalTasks := len(cfg.Targets) * len(cfg.Ports)
	if totalTasks == 0 {
		return nil
	}

	// 1. 规范化并发数：如果总共只有 5 个任务，没必要启动 100 个 Worker
	workers := cfg.Concurrency
	if workers <= 0 {
		workers = 100
	}
	if workers > totalTasks {
		workers = totalTasks
	}

	tasks := make(chan Task, workers*2)
	results := make(chan Result, workers*2)

	// 2. 启动生产者（Producer）：负责把 IP x Port 喂进 tasks
	go func() {
		defer close(tasks) // 喂完所有任务（或中途取消）后必须关闭 tasks，通知 Worker 下班
		for _, ip := range cfg.Targets {
			for _, port := range cfg.Ports {
				select {
				case tasks <- Task{IP: ip, Port: port}:
				case <-ctx.Done():
					return // 外部取消时立刻退出，防止 tasks 满时阻塞泄漏
				}
			}
		}
	}()

	// 3. 启动固定数量的 Worker Pool 并发消费
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range tasks {
				if ctx.Err() != nil {
					return
				}
				if res, ok := scanPort(ctx, task.IP, task.Port, cfg.Timeout, cfg.GrabBanner); ok {
					select {
					case results <- res:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}

	// 4. 启动监督协程（Closer）：必须另起协程等待所有 Worker 结束再关闭 results
	go func() {
		wg.Wait()
		close(results)
	}()

	// 5. 收集器（Collector，当前协程）：阻塞读取直到 results 被关闭
	var openPorts []Result
	for res := range results {
		openPorts = append(openPorts, res)
	}

	// 6. 排序：并发扫回来的结果是乱序的，按 IP 数值 + 端口升序排列
	sort.Slice(openPorts, func(i, j int) bool {
		ipA := net.ParseIP(openPorts[i].IP)
		ipB := net.ParseIP(openPorts[j].IP)
		if cmp := bytes.Compare(ipA, ipB); cmp != 0 {
			return cmp < 0 // 用 IP 字节序比较，避免 "10" 排在 "2" 前面
		}
		return openPorts[i].Port < openPorts[j].Port
	})

	return openPorts
}
