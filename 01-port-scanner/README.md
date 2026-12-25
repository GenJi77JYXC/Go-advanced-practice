# 01-port-scanner

基于 Go 语言实现的轻量级高并发 TCP 端口与服务 Banner 扫描器，用于练习 Goroutine Worker Pool 并发调度、Channel 通信、Context 优雅取消及网络 I/O 超时控制。

## 核心特性

- **灵活的目标与端口解析**：支持单 IP、域名、IPv4 CIDR 网段（如 `192.168.1.0/24`）及逗号/范围端口表达式（如 `22,80,8000-8080`），自动去重与排序。
- **可控并发调度**：基于 Producer + Worker Pool + Collector 流水线模型控制最大并发协程数，避免海量连接耗尽文件描述符。
- **两段式 Banner 抓取与服务识别**：
    - 优先等待服务端主动发送欢迎信息（SSH、FTP、SMTP、MySQL 等）；
    - 读超时后自动发送轻量 HTTP `HEAD` 探针探测被动型服务（HTTP、Redis 等）；
    - 采用“前缀优先 + 包含匹配 + 常见端口字典兜底”三阶策略识别服务类型。
- **优雅中断**：监听 `SIGINT` / `SIGTERM`（`Ctrl+C`），中断时立即停止新探测并输出已扫描到的部分结果。

## 目录结构

```text
01-port-scanner/
├── cmd/scanner/main.go          # CLI 参数解析、信号监听与结果表格输出
├── internal/
│   ├── parser/                  # IP / CIDR / 端口范围解析及单元测试
│   └── scanner/                 # 端口探测、Banner 清洗识别与 Worker Pool 并发引擎
└── go.mod
```

## 快速开始

### 运行方式

```powershell
# 直接运行（默认扫描 127.0.0.1 常用端口）
go run ./cmd/scanner

# 自定义目标、端口范围、并发数与超时时间
go run ./cmd/scanner -t 127.0.0.1 -p 1-10000 -c 200 -timeout 300ms

# 查看完整帮助信息
go run ./cmd/scanner -h
```

### 编译为可执行文件

```powershell
go build -o scanner.exe ./cmd/scanner
.\scanner.exe -t 192.168.1.0/24 -p 22,80,443,3306,6379 -c 200
```

## 命令行参数说明

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-t` | `127.0.0.1` | 目标 IP、IPv4 CIDR 网段或域名（多个用英文逗号分隔） |
| `-p` | `22,80,443,3306,6379,8080` | 端口或端口范围（如 `80,443,8000-8080`） |
| `-c` | `100` | 并发 Worker 协程数量 |
| `-timeout` | `800ms` | 单次 TCP 建连与 Banner 读取超时时间 |
| `-banner` | `true` | 是否开启服务 Banner 抓取（关闭需传 `-banner=false`） |

## 运行示例

```text
$ go run ./cmd/scanner -t 127.0.0.1 -p 1-10000 -c 200 -timeout 300ms
Scanning 1 target(s) x 10000 port(s) (workers=200, timeout=300ms)...

IP          PORT   STATE   SERVICE   BANNER
127.0.0.1   3306   open    mysql     J
127.0.0.1   6379   open    redis     -ERR unknown command `HEAD`, with args beginning with: `/`, `HTTP/1.0`,
127.0.0.1   9210   open    http      HTTP/1.1 200 OK

Done! Found 3 open port(s) in 962ms.
```

## 运行单元测试

项目采用本地 `net.Listen("tcp", "127.0.0.1:0")` Mock 服务端进行离线确定性测试，不依赖外部网络：

```powershell
go test -v ./...

# 若已配置 GCC / CGO 环境，建议带上竞态检测：
go test -race -v ./...
```