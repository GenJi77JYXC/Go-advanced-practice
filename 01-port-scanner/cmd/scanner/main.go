package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/01-port-scanner/internal/parser"
	"github.com/GenJi77JYXC/Go-advanced-practice/01-port-scanner/internal/scanner"
)

func main() {
	// 1. 定义 flag 参数并 flag.Parse()
	targetExpr := flag.String("t", "127.0.0.1", "目标IP、CIDR网段或域名，多个用逗号分隔")
	portExpr := flag.String("p", "22,80,443,3306,6379,8080", "端口或范围，如 80,8000-8080")
	concurrency := flag.Int("c", 100, "并发协程数")
	timeout := flag.Duration("timeout", 800*time.Millisecond, "单次建连与读取超时时间")
	grabBanner := flag.Bool("banner", true, "是否抓取服务Banner")
	flag.Parse()

	// 2. 调用 parser.ParseTargets 和 parser.ParsePorts（报错则写入 os.Stderr 并 os.Exit(1)）

	targets, err := parser.ParseTargets(*targetExpr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing targets: %v\n", err)
		os.Exit(1)
	}

	ports, err := parser.ParsePorts(*portExpr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing ports: %v\n", err)
		os.Exit(1)
	}

	// 3. 创建 signal.NotifyContext 监听中断信号（记得 defer stop()）
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 4. 打印启动提示 -> 记录 start 时间 -> 调用 scanner.Run -> 计算耗时
	fmt.Printf("Scanning %d target(s) x %d port(s) (workers=%d, timeout=%s)...\n\n",
		len(targets), len(ports), *concurrency, *timeout)

	start := time.Now()
	results := scanner.Run(ctx, scanner.Config{
		Targets:     targets,
		Ports:       ports,
		Concurrency: *concurrency,
		Timeout:     *timeout,
		GrabBanner:  *grabBanner,
	})
	elapsed := time.Since(start)
	// 5. 判断是否被中断 -> 若结果为空提示未发现开放端口 -> 否则用 tabwriter 对齐打印并 Flush -> 打印耗时总结
	if ctx.Err() != nil {
		fmt.Println("\n[!] Scan interrupted by user, showing partial results:")
	}

	if len(results) == 0 {
		fmt.Printf("No open ports found (elapsed %s).\n", elapsed.Round(time.Millisecond))
		return
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "IP\tPORT\tSTATE\tSERVICE\tBANNER")
	for _, r := range results {
		fmt.Fprintf(w, "%s\t%d\topen\t%s\t%s\n", r.IP, r.Port, r.Service, r.Banner)
	}
	_ = w.Flush()

	fmt.Printf("\nDone! Found %d open port(s) in %s.\n", len(results), elapsed.Round(time.Millisecond))
}
