package miniweb

import "slices"

type RouterGroup struct {
	prefix      string
	middlewares []HandlerFunc
	engine      *Engine
}

func (g *RouterGroup) Group(prefix string) *RouterGroup {
	return &RouterGroup{
		prefix:      joinPaths(g.prefix, prefix),
		middlewares: slices.Clone(g.middlewares), // 拷贝副本，防止子分组互相污染底层数组
		engine:      g.engine,
	}
}

func (g *RouterGroup) Use(mws ...HandlerFunc) {
	for _, mw := range mws {
		if mw != nil {
			g.middlewares = append(g.middlewares, mw)
		}
	}
}

func (g *RouterGroup) Handle(method, path string, handlers ...HandlerFunc) {
	fullPath := joinPaths(g.prefix, path)
	// 把当前分组累积的中间件 + 业务 handler 拼成一条完整执行链
	chain := make([]HandlerFunc, 0, len(g.middlewares)+len(handlers))
	chain = append(chain, g.middlewares...)
	chain = append(chain, handlers...)
	g.engine.addRoute(method, fullPath, chain)
}

func (g *RouterGroup) GET(path string, handlers ...HandlerFunc)  { g.Handle("GET", path, handlers...) }
func (g *RouterGroup) POST(path string, handlers ...HandlerFunc) { g.Handle("POST", path, handlers...) }
func (g *RouterGroup) PUT(path string, handlers ...HandlerFunc)  { g.Handle("PUT", path, handlers...) }
func (g *RouterGroup) DELETE(path string, handlers ...HandlerFunc) {
	g.Handle("DELETE", path, handlers...)
}

func joinPaths(base, rel string) string {
	if rel == "" {
		return base
	}
	if base == "" {
		return rel
	}
	// 复用类似 singleJoiningSlash 的规则，注意去掉中间多余的 "/"
	if base[len(base)-1] == '/' && rel[0] == '/' {
		return base + rel[1:]
	}
	if base[len(base)-1] != '/' && rel[0] != '/' {
		return base + "/" + rel
	}
	return base + rel
}
