# 06-reverse-proxy

不直接套用 `httputil.NewSingleHostReverseProxy`，而是基于 `http.Transport.RoundTrip` 从零手写实现的企业级 HTTP 反向代理网关，集成了普通轮询与平滑加权负载均衡、防抖主动健康检查、故障转移重试、`sync.Pool` 缓冲区复用，并直接复用了项目 5 的 `pkg/graceful` 实现分阶段优雅停机。

## 核心特性

- **底层 `RoundTripper` 手写反向代理转发**：
    - 使用 `http.Transport.RoundTrip` 透传 `301/302` 重定向与 `Set-Cookie`（避免 `http.Client.Do` 自动跟随重定向）；
    - 重写目标 `Scheme / Host / Path` 并清空 `RequestURI`，严格按 RFC 7230 清理请求与响应中的标准及 `Connection` 指定的自定义 `Hop-by-hop` 逐跳头；
    - 自动注入与追加 `X-Forwarded-For`、`X-Forwarded-Host`、`X-Forwarded-Proto` 代理链路头；
    - 结合 `sync.Pool`（缓存 `*[]byte` 32KB 切片指针）与 `io.CopyBuffer` 实现低 GC 压力流式响应拷贝。
- **双模式负载均衡调度**：
    - **普通轮询（`round_robin`）**：环形游标依次分发并跳过不可用节点；
    - **平滑加权轮询（`weighted`，Nginx 同款算法）**：按权重平滑交错调度（如 `5:1:1` 分发为 `A, A, B, A, C, A, A`），消除突发流量毛刺。
- **主动健康检查与故障转移（Failover）**：
    - 后台并发探测各后端健康端点（默认 `/healthz`），支持连续失败阈值（`FailThreshold`）自动摘除与连续成功阈值（`RecoverThreshold`）自动复活，防止单次抖动误杀；
    - 对无请求体幂等请求（如 `GET`/`HEAD`），若单次建连失败自动拉黑该节点并切换下一台健康节点重试，降低瞬时宕机影响。
- **集成 `pkg/graceful` 有序停机**：
    - `StageIngress` 优先排空网关 HTTP 在途请求 $\rightarrow$ `StageWorker` 停止健康检查协程 $\rightarrow$ `StageResource` 清理 `Transport` 空闲连接池。

## 目录结构

```text
06-reverse-proxy/
├── cmd/gateway/main.go          # 网关 CLI 入口（支持真实后端代理与 -demo 一键本地演练）
├── internal/proxy/
│   ├── types.go                 # Backend 运行时状态、Config 校验与 ParseBackends
│   ├── balancer.go              # 轮询 & Nginx 平滑加权轮询负载均衡器
│   ├── health.go                # 并发主动健康检查器（带防抖摘除与恢复阈值）
│   ├── handler.go               # 手写 ServeHTTP 反向代理核心与 Hop-by-hop 头清洗
│   ├── balancer_test.go         # 轮询、5:1:1 平滑交错序列与并发安全测试
│   └── proxy_test.go            # 头清洗、302 透传、故障转移、健康摘除恢复与优雅停机测试
├── go.mod                       # 关联 ../05-graceful-shutdown/pkg/graceful
└── README.md
```

## 快速开始

### 1. 一键 `-demo` 模式体验负载均衡与故障摘除

```powershell
# 自动启动 3 台权重为 5:1:1 的模拟后端，网关监听 :8080
go run ./cmd/gateway -demo
```

在另一个终端测试平滑加权分发及健康摘除恢复：

```powershell
# 连发 7 次请求，观察 5:1:1 平滑交错路由效果
1..7 | ForEach-Object { curl.exe -s http://127.0.0.1:8080/hello }

# 访问某台后端的 /toggle 接口模拟不健康，等待 4 秒观察自动摘除与再次恢复
curl.exe http://127.0.0.1:<backend_port>/toggle
```

### 2. 代理真实后端集群

```powershell
go run ./cmd/gateway -addr :8080 -strategy weighted -backends "http://127.0.0.1:9001=3,http://127.0.0.1:9002=1"
```

## 命令行参数说明

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-addr` | `:8080` | 网关 HTTP 监听地址 |
| `-backends` | `""` | 逗号分隔的后端列表，支持 `=权重` 后缀（非 `-demo` 时必填） |
| `-strategy` | `weighted` | 负载均衡策略：`round_robin` 或 `weighted` |
| `-health-path` | `/healthz` | 主动健康检查 HTTP 路径 |
| `-health-interval` | `2s` | 主动巡检间隔时间（`0` 表示关闭后台巡检） |
| `-demo` | `false` | 是否启动内置 3 台 `5:1:1` 模拟后端进行本地演示 |

## 运行单元测试

```powershell
go test -race -v ./...
```