# 05-graceful-shutdown

面向 Go 微服务的通用优雅停机与系统信号调度模块（`pkg/graceful`），支持分阶段有序关闭、同阶段并发排空、资源 LIFO 逆序释放、总超时兜底、二次信号强制退出以及 Hook Panic 隔离。

## 核心特性

- **三阶段有序停机模型**：
    1. **`StageIngress`（流量入口层，并发执行）**：关闭 `*http.Server`、TCP/gRPC Server 监听并排空在途请求，共享超时预算不互相拖累；
    2. **`StageWorker`（后台任务层，并发执行）**：通知异步消费协程、定时调度器停止拉取新任务并等待手头任务完成；
    3. **`StageResource`（底层资源层，LIFO 逆序依次执行）**：按注册逆序释放数据库连接池、缓存客户端与异步日志刷盘，确保最后释放日志组件。
- **完备的异常与信号防护**：
    - **首次信号优雅排空**：监听 `SIGINT` / `SIGTERM` 或外部 `Context` 取消，统一触发分阶段清理；
    - **二次信号立即强退**：优雅停机期间若再次收到中断信号（连按两次 `Ctrl+C`），立即返回 `ErrForceShutdown` 退出；
    - **总超时兜底**：超出 `ShutdownTimeout` 自动返回 `ErrShutdownTimeout`，防止死锁协程阻塞进程退出；
    - **Panic 隔离与错误聚合**：每个 Hook 均带 `recover()` 保护并转化为 `error`，通过 `errors.Join` 汇总返回，单个组件异常绝不影响其余关键资源的释放。
- **无侵入接口设计**：
    - 兼容标准库 `*http.Server`（实现 `Shutdown(context.Context) error` 即可接入）与 `io.Closer`。

## 目录结构

```text
05-graceful-shutdown/
├── cmd/demo/main.go             # 实战演示：HTTP 慢接口(/slow) + 后台 Worker + 模拟连接池/日志资源
├── pkg/graceful/
│   ├── types.go                 # Stage 阶段枚举、Server/Hook 接口、Config 与哨兵错误
│   ├── manager.go               # Manager 注册中心、信号状态机、Panic 隔离与分阶段调度引擎
│   └── manager_test.go          # 阶段顺序、并发性、真实 HTTP 在途请求放行、二次信号与超时测试
├── go.mod
└── README.md
```

## 快速开始

### 1. 运行实战演示程序

```powershell
# 启动演示服务（监听 :8080）
go run ./cmd/demo
```

另开一个终端发起耗时 4 秒的慢请求，随后立即在服务端终端按 `Ctrl+C` 观察现象：

```powershell
curl.exe http://127.0.0.1:8080/slow
```

* 按 **1 次 `Ctrl+C`**：服务端拒绝新连接，等待 `/slow` 完整处理完返回给客户端后，再依次排空 `mq-worker` $\rightarrow$ 关闭 `db-pool` $\rightarrow$ 刷盘 `logger`；
* 连按 **2 次 `Ctrl+C`**：立即中断等待并强制退出。

### 2. 代码集成示例

```go
mgr := graceful.NewManager(graceful.Config{
	ShutdownTimeout: 10 * time.Second,
})

// 按初始化顺序注册资源（停机时自动逆序关闭：先关 dbPool，再刷盘 logger）
mgr.AddCloser("logger", logger)
mgr.AddCloser("db-pool", dbPool)
mgr.AddWorker("mq-worker", stopWorkerFn)
mgr.AddServer("http", httpServer)

if err := mgr.Run(context.Background(), func(ctx context.Context) error {
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}); err != nil {
	log.Fatalf("shutdown error: %v", err)
}
```

## 运行单元测试

通过注入可测试的信号通道，离线确定性验证阶段顺序、在途 HTTP 请求保护、Hook Panic 隔离与二次强退逻辑：

```powershell
go test -race -v ./...
```