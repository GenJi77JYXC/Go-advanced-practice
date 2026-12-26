# 02-concurrent-downloader

基于 Go 语言实现的高并发多线程 HTTP 文件下载器（支持断点续传），重点实践 HTTP `Range` 分片协议、`errgroup` 并发控制、`os.File.WriteAt` 流式随机写、原子状态持久化及大文件传输长连接调优。

## 核心特性

- **智能资源探测（`HEAD` + `Range GET` 降级）**：
    - 优先发送 `HEAD` 获取文件大小与 `Accept-Ranges`；遇对象存储预签名链接等拒绝 `HEAD`（`403`/`405`/`501`）场景时，自动降级为 `GET Range: bytes=0-0` 探测；
    - 自动解析 `Content-Disposition`（含 RFC 2231 中文文件名）与重定向后最终 URL 路径，并过滤路径穿越字符（`../`、`..\`）防止覆盖系统文件；
    - 遇不支持分片或未知 `Content-Length` 的服务时，自动降级为单协程流式下载。
- **高并发流式写入与防断流校验**：
    - 基于 `golang.org/x/sync/errgroup` + `SetLimit` 调度并发分片，任一分片失败可联动取消；
    - 采用固定 32KB 缓冲流式读取并通过 `os.File.WriteAt` 并发随机写，避免大文件 `ReadAll` 内存溢出；
    - 校验 `206 Partial Content` 状态码与分片实际写入字节数，捕获提前断流（Truncated）并按分片断点自动退避重试。
- **崩溃安全与断点续传**：
    - 下载过程写入 `<file>.part`，通过 `atomic` 无锁快照与 `.tmp -> Rename` 原子写策略定期及退出前持久化 `<file>.meta.json`；
    - 支持 `Ctrl+C` 优雅暂停，再次运行相同命令自动校验 URL、总大小、`.part` 尺寸及分片连续性后无缝续传；全部完成后自动重命名并清理元数据。
- **长连接 Transport 调优与实时进度条**：
    - 仅在 `http.Transport` 层限制建连、TLS 与响应头超时，不设全局 `Client.Timeout` 避免长耗时大文件下载被误掐断，并按并发数调大 `MaxIdleConnsPerHost` 复用连接池；
    - 终端单行动态刷新进度条、百分比、已下载大小与实时速率。

## 目录结构

```text
02-concurrent-downloader/
├── cmd/downloader/main.go          # CLI 参数解析、Transport 调优、Ctrl+C 信号与进度条渲染
├── internal/downloader/
│   ├── types.go                    # Config、FileInfo、Chunk、FileMeta 数据模型
│   ├── probe.go                    # HTTP 资源探测与安全文件名解析
│   ├── storage.go                  # 断点元数据原子读写与一致性校验
│   ├── engine.go                   # 分片切分、errgroup 并发调度、流式 WriteAt 与降级下载
│   ├── probe_test.go               # 探测与文件名安全清洗单元测试
│   ├── engine_test.go              # 并发完整性、重试恢复、降级与取消测试
│   └── storage_test.go             # 元数据校验与端到端断点续传测试
├── go.mod
└── README.md
```

## 快速开始

### 运行方式

```powershell
# 下载文件（默认 8 并发、自动识别文件名）
go run ./cmd/downloader -url https://dl.google.com/go/go1.24.0.windows-amd64.zip

# 指定输出文件名、并发数与重试次数
go run ./cmd/downloader -url https://example.com/archive.zip -o my-archive.zip -c 16 -retries 5

# 查看帮助信息
go run ./cmd/downloader -h
```

### 编译为可执行文件

```powershell
go build -o downloader.exe ./cmd/downloader
.\downloader.exe -url https://example.com/archive.zip -c 8
```

## 命令行参数说明

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-url` | *(必填)* | 待下载的文件 URL（支持 HTTP/HTTPS 及环境代理） |
| `-o` | `""` | 输出文件路径（默认使用服务端或 URL 推断的文件名） |
| `-c` | `8` | 并发分片下载协程数 |
| `-retries` | `3` | 单个分片下载失败后的最大重试次数 |
| `-timeout` | `15s` | 建连、TLS 握手与响应头等待超时时间 |

## 运行示例

```text
$ go run ./cmd/downloader -url https://dl.google.com/go/go1.24.0.windows-amd64.zip -c 8
[============>            ]  51.4%  142.30 MB / 276.85 MB  (18.42 MB/s)
[!] Download paused. Progress saved; re-run the same command to resume.

$ go run ./cmd/downloader -url https://dl.google.com/go/go1.24.0.windows-amd64.zip -c 8
[=========================] 100.0%  276.85 MB / 276.85 MB  (21.15 MB/s)
Done! Total elapsed: 6.42s
```

## 运行单元测试

全部测试基于 `net/http/httptest` + `http.ServeContent` 构建本地离线支持 `Range` 的 Mock 服务端，覆盖并发下载、断流重传与断点续传全流程：

```powershell
go test -race -v ./...
```