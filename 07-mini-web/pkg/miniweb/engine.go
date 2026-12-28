package miniweb

import (
	"net/http"
	"slices"
	"sync"
)

type Engine struct {
	*RouterGroup
	trees map[string]*node // 按 HTTP Method 分树存储（GET 一棵，POST 一棵...）
	pool  sync.Pool
}

func New() *Engine {
	e := &Engine{
		trees: make(map[string]*node),
	}
	e.RouterGroup = &RouterGroup{engine: e}
	e.pool = sync.Pool{
		New: func() any {
			return newContext()
		},
	}
	return e
}

// Default 返回自带 Logger 和 Recovery 中间件的开箱即用实例
func Default() *Engine {
	e := New()
	e.Use(Logger(), Recovery()) // Logger 在外，Recovery 在内
	return e
}

func (e *Engine) addRoute(method, pattern string, handlers []HandlerFunc) {
	if e.trees[method] == nil {
		e.trees[method] = newNode("")
	}
	e.trees[method].insert(pattern, handlers)
}

func (e *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 1. 从 sync.Pool 借出并初始化 Context，结束时清理引用再归还
	c := e.pool.Get().(*Context)
	c.reset(w, r)
	defer func() {
		c.clearRefs()
		e.pool.Put(c)
	}()

	// 2. 按 Method 找对应前缀树匹配路由
	if root := e.trees[r.Method]; root != nil {
		if n := root.search(r.URL.Path, &c.params); n != nil {
			c.handlers = n.handlers
			c.Next()
			return
		}
	}

	// 3. 未命中路由（404）：也让全局中间件（如 Logger/Recovery）包裹执行，确保 404 也能记录日志
	notFound := func(ctx *Context) {
		ctx.String(http.StatusNotFound, "404 page not found\n")
	}
	if len(e.middlewares) > 0 {
		chain := make([]HandlerFunc, 0, len(e.middlewares)+1)
		chain = append(chain, slices.Clone(e.middlewares)...)
		chain = append(chain, notFound)
		c.handlers = chain
		c.Next()
	} else {
		notFound(c)
	}
}

func (e *Engine) Run(addr string) error {
	return http.ListenAndServe(addr, e)
}
