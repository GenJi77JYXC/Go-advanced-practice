# 01-port-scanner

基于 Go 语言实现的高并发 TCP 端口与服务扫描器，用于快速排查本地或授权网段内的主机开放端口、抓取服务 Banner 并识别常见服务类型。

## 核心特性

- **灵活的目标与端口解析**：支持单 IP（IPv4/IPv6）、CIDR 网段（`/16` ~ `/32`）、域名及逗号混合输入；支持端口范围（如 `22,80,8000-8080`），自动去重与排序。
- **Worker Pool 并发控制**：采用「生产者 - 固定 Worker 池 - 收集器」流水线调度，避免海量端口扫描时创建过多 Goroutine 导致文件描述符（FD）耗尽。
- **两段式服务识别**：
    1. **被动读取**：建连后短暂等待服务端主动发送的欢迎信息（如 SSH、FTP、MySQL）。
    2. **主动探针**：若读超时则发送轻量 `HEAD / HTTP/1.0` 探测请求（如 HTTP、Redis）。
    3. **分级识别**：优先通过前缀规则（`HasPrefix`）与包含规则（`Contains`）匹配 Banner 指纹，未命中时回退至常见端口字典。
- **优雅中断**：监听 `SIGINT` (`Ctrl+C`) / `SIGTERM` 信号，通过 `context.Context` 立即中止未完成探测，并完整输出已扫描到的部分结果。

## 目录结构

```text
01-port-scanner/
├── cmd/scanner/          # CLI 入口（参数解析、信号监听、表格输出）
├── internal/
│   ├── parser/           # 目标（IP/CIDR/域名）与端口范围解析器
│   └── scanner/          # 端口探测、Banner 清洗与 Worker Pool 并发引擎
├── go.mod
└── README.md
```

## 快速开始

### 直接运行

```bash
# 1. 扫描本机默认常用端口
go run ./cmd/scanner

# 2. 扫描本机 1-10000 端口，200 并发，超时 300ms
go run ./cmd/scanner -t 127.0.0.1 -p 1-10000 -c 200 -timeout 300ms

# 3. 全端口扫描（推荐两步法：先关 Banner 快速摸排全端口，再针对开放端口识别服务）
go run ./cmd/scanner -t 127.0.0.1 -p 1-65535 -c 500 -timeout 200ms -banner=false
go run ./cmd/scanner -t 127.0.0.1 -p 135,445,3306,6379,9210 -banner=true

# 4. 扫描网段
go run ./cmd/scanner -t 192.168.1.0/24 -p 22,80,443,3306,6379 -c 300 -banner=false
```

### 编译为可执行文件

```bash
go build -o scanner.exe ./cmd/scanner
./scanner.exe -h
```

## 参数说明

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-t` | `127.0.0.1` | 目标 IP、CIDR 网段或域名（多个用逗号分隔） |
| `-p` | `22,80,443,3306,6379,8080` | 端口或端口范围（如 `80,8000-8080`、`1-65535`） |
| `-c` | `100` | 并发 Worker 协程数 |
| `-timeout` | `800ms` | 单次 TCP 建连与 Banner 读取超时时间 |
| `-banner` | `true` | 是否开启服务 Banner 抓取（关闭需使用 `-banner=false`） |

### 全端口扫描调优建议

- **合理控制并发数（`-c`）**：在 Windows 环境下建议将 `-c` 控制在 `300~800` 之间。并发过高（如数千以上）会导致短时间内大量连接处于 `TIME_WAIT` 状态，从而耗尽系统临时端口引起漏报。
- **善用两步法扫描**：扫描远程带防火墙主机时，未开放端口可能会静默丢包并等满 `-timeout`；先使用 `-banner=false` 配合较短超时（`200ms~300ms`）扫出开放端口，再开启 `-banner=true` 精准识别服务，效率最高。

## 输出示例

```text
Scanning 1 target(s) x 10000 port(s) (workers=200, timeout=300ms)...

IP          PORT   STATE   SERVICE   BANNER
127.0.0.1   3306   open    mysql     J
127.0.0.1   6379   open    redis     -ERR unknown command `HEAD`, with args beginning with: `/`, `HTTP/1.0`,
127.0.0.1   9210   open    http      HTTP/1.1 200 OK

Done! Found 3 open port(s) in 962ms.
```

## 运行测试

所有网络探测与并发调度测试均基于本地随机空闲端口（`127.0.0.1:0`）自建 Mock Server 完成，不依赖外部网络：

```bash
# 运行全部单元测试
go test -v ./...

# 开启并发竞态检测（Windows 需开启 CGO 并配置 GCC）
go test -race -v ./...
```

> ⚠️ **免责声明**：本工具仅用于本地开发调试、自有服务器运维排查及授权范围内的网络测试，请勿用于任何未授权的扫描行为。