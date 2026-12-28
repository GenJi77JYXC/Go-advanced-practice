# 07-mini-web

参考 Gin / Chi 设计思想，基于 Go 标准库 `net/http` 从零手写的轻量级 Web 路由与中间件框架（`pkg/miniweb`），重点实践前缀树动态路由、洋葱模型中间件链、`sync.Pool` 上下文零泄漏复用与路由分组隔离。

## 核心特性

- **前缀树动态路由引擎（Trie + 递归回溯）**：
    - 按 HTTP Method 分树存储，静态子节点采用 `map` 实现 $O(1)$ 直达；
    - 支持静态路径、路径参数（`/users/:id/orders/:oid`）与尾部通配符（`/static/*filepath`），严格遵循 **`静态 > :param > *wild`** 匹配优先级；
    - 匹配支持递归回溯（如同时存在 `/users/profile` 与 `/users/:id/settings` 时，请求 `/users/profile/settings` 可回溯命中 `:id="profile"`）；
    - 启动期自动校验路由冲突（重复路由、同层 `:id` 与 `:name` 冲突、通配符不在末尾等）并立即 `panic` 暴露。
- **洋葱模型中间件链与分组隔离**：
    - 通过 `Context.Next()`（`for` 循环游标推进）与 `Context.Abort()` 实现请求前后双向拦截及短路鉴权；
    - `RouterGroup` 支持无限嵌套路由前缀，创建子分组时使用 `slices.Clone` 深拷贝父级中间件切片，防止底层数组污染；
    - 全局中间件同样包裹 404 请求，保证日志记录与 Panic 防护无死角；内置 `Logger()` 与 `Recovery()`（注意 `Logger` 置于 `Recovery` 外层以准确捕获 `500` 状态码）。
- **`sync.Pool` 高性能复用与防内存泄漏**：
    - 请求级 `*Context` 由 `sync.Pool` 托管，`reset()` 时使用 `params[:0]` 与 `clear(keys)` 复用底层容量；归还前调用 `clearRefs()` 清空 `W / R / handlers` 引用防止 GC 泄漏。

## 目录结构

```text
07-mini-web/
├── cmd/demo/main.go             # RESTful 接口、/api/v1 鉴权分组、通配符与 Panic 恢复演示
├── pkg/miniweb/
│   ├── context.go               # Context 封装、Next/Abort 洋葱模型、Param/Query/BindJSON/JSON
│   ├── trie.go                  # 前缀树节点、路径切分、冲突校验与递归回溯匹配
│   ├── group.go                 # RouterGroup 嵌套分组与中间件继承
│   ├── engine.go                # Engine (实现 http.Handler)、sync.Pool 托管与 404 链路
│   ├── middleware.go            # 内置 Logger / Recovery 中间件
│   ├── trie_test.go             # 前缀树匹配、优先级回溯与冲突 Panic 单元测试
│   └── engine_test.go           # 洋葱执行序、分组隔离、并发池安全与 Benchmark 基准测试
├── go.mod
└── README.md
```

## 快速开始

### 1. 启动演示服务

```powershell
go run ./cmd/demo
```

测试接口：

```powershell
# 1. 未带鉴权参数访问分组接口 -> 返回 401
curl.exe "http://127.0.0.1:8080/api/v1/users/42?tab=profile"

# 2. 携带 token=secret 访问动态参数接口 -> 返回 200 JSON
curl.exe "http://127.0.0.1:8080/api/v1/users/42?tab=profile&token=secret"

# 3. 通配符路由
curl.exe "http://127.0.0.1:8080/static/css/main.css"

# 4. 触发 Panic 验证 Recovery 兜底返回 500 且进程不崩溃
curl.exe "http://127.0.0.1:8080/panic"
```

### 2. 框架使用示例

```go
r := miniweb.Default() // 内置 Logger() + Recovery()

v1 := r.Group("/api/v1")
v1.Use(AuthMiddleware())
{
	v1.GET("/users/:id", func(c *miniweb.Context) {
		c.JSON(http.StatusOK, map[string]string{
			"id": c.Param("id"),
		})
	})
}

log.Fatal(r.Run(":8080"))
```

## 性能基准测试（Benchmark）

测试环境：`Windows amd64` / `Intel Core i9-14900HX`

```powershell
go test -bench . -benchmem ./pkg/miniweb
```

```text
BenchmarkEngine_ParamRouteWithPool-32   8524094   143.9 ns/op   128 B/op   2 allocs/op
```

> 单核每次动态参数路由调度仅耗时 **143.9 ns**；`sync.Pool` 实现了 `Context` 与 `Params` 零分配复用，仅有的 `2 allocs/op`（128B）来自路径切分切片（后续阶段将结合 `pprof` 优化为零分配）。

## 运行单元测试

```powershell
go test -race -v ./...
```