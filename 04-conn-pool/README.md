# 04-conn-pool

参考 Go 标准库 `database/sql` 连接池设计思想，从零实现的支持超时排队、健康探活、空闲/最大生命周期回收的高并发通用 TCP 连接池。

## 核心特性

- **对标 `database/sql` 的并发调度模型（`Mutex + LIFO 空闲栈 + Waiter 等待队列`）**：
    - 支持 `MaxActive` 与 `MaxIdle` 独立控制；空闲连接采用 LIFO 复用保持热连接活跃、冷连接自然淘汰；
    - 严守 **“不在锁内做任何网络 I/O”** 原则：`Factory` 建连、`Ping` 探活与 `conn.Close()` 全部在释放互斥锁后执行；
    - 池满排队时，归还的连接在锁内优先直交首个等待者的缓冲通道（`cap=1`）减少入队开销；若等待协程因 `ctx.Done()` 超时退出时刚好发生交接，兜底领出并安全还池，彻底杜绝连接泄漏。
- **`PooledConn` 无感接口包装**：
    - 内嵌 `net.Conn`，业务方沿用习惯的 `defer conn.Close()` 即可自动还池；
    - 内置重复 `Close()` 幂等防呆保护（避免二次还池破坏活跃计数），并支持 `MarkUnusable()` 显式销毁坏连接。
- **全生命周期管理与观测指标**：
    - 支持 `IdleTimeout`（空闲超时）、`MaxLifetime`（最大存活时间）、`Ping` 借前探活及后台定时巡检协程；
    - `Pool.Close()` 幂等关闭所有空闲连接、唤醒全部排队协程返回 `ErrPoolClosed` 并等待后台巡检协程安全退出；
    - 提供 `Stats()` 实时输出 `Active`、`Idle`、`Waiters`、`TotalGets`、`TotalTimeouts` 指标。

## 目录结构

```text
04-conn-pool/
├── cmd/demo/main.go             # 短连接直连 vs 连接池复用性能对比压测工具
├── internal/pool/
│   ├── types.go                 # Config 配置校验、Stats 指标与哨兵错误定义
│   ├── conn.go                  # PooledConn 包装器（Close 拦截还池、MarkUnusable、防双关）
│   ├── pool.go                  # Get 三路分支、release 转交/入队、后台巡检与 Close 停机
│   └── pool_test.go             # 配置校验、超时交接竞争、坏连接淘汰、真实 TCP 压测与防泄漏断言
├── go.mod
└── README.md
```

## 快速开始

### 运行性能对比压测

```powershell
# 40 并发协程跑 2000 次 TCP Echo 请求，对比短连接与 MaxActive=10 连接池
go run ./cmd/demo -n 2000 -c 40 -max-active 10
```

### 实测对比结果（本机回环 40 并发 / 2000 次请求）

| 模式 | 总耗时 | QPS | 服务端新建 TCP 连接数 |
| :--- | :--- | :--- | :--- |
| 短连接直连（No Pool） | `264ms` | `7,564.1` | `2000` |
| **连接池复用（`MaxActive=10`）** | **`27ms`** | **`73,939.1`** | **`10`** |

> 结论：连接池减少建连 **200.0x**，吞吐提升 **9.78x**（在跨机房或带 TLS/数据库鉴权场景下收益更显著）。

## 代码集成示例

```go
p, err := pool.NewPool(pool.Config{
	MaxActive:         20,
	MaxIdle:           10,
	IdleTimeout:       30 * time.Second,
	MaxLifetime:       5 * time.Minute,
	IdleCheckInterval: 10 * time.Second,
	Factory: func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", "127.0.0.1:6379")
	},
})
if err != nil {
	log.Fatal(err)
}
defer p.Close()

ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
defer cancel()

conn, err := p.Get(ctx)
if err != nil {
	return err
}
defer conn.Close() // 自动归还连接池

// 若读写遇到异常，标记为坏连接避免下个请求踩坑
if _, err := conn.Write(payload); err != nil {
	conn.MarkUnusable()
	return err
}
```

## 运行单元测试

包含基于 `net.Pipe` 的极限超时交接竞争压测，以及基于真实 TCP Server 的 `created == closed` 零泄漏断言：

```powershell
go test -race -v ./...
```