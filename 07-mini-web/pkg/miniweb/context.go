// Package miniweb implements a lightweight HTTP web framework.
package miniweb

import (
	"encoding/json"
	"net/http"
)

type HandlerFunc func(*Context)

type Param struct {
	Key   string
	Value string
}

type Context struct {
	W          http.ResponseWriter
	R          *http.Request
	handlers   []HandlerFunc
	index      int
	params     []Param
	keys       map[string]any
	StatusCode int
	written    bool // 防止重复调用 WriteHeader 触发 http: superfluous response.WriteHeader 告警
}

func newContext() *Context {
	return &Context{
		index:  -1,
		params: make([]Param, 0, 8),
	}
}

// 借出初始化
func (c *Context) reset(w http.ResponseWriter, r *http.Request) {
	c.W = w
	c.R = r
	c.handlers = nil
	c.index = -1
	c.params = c.params[:0]
	clear(c.keys)
	c.StatusCode = 0
	c.written = false
}

// 归还清理引用
func (c *Context) clearRefs() {
	c.W = nil
	c.R = nil
	c.handlers = nil
	clear(c.keys)
}

func (c *Context) Next() {
	c.index++
	for c.index < len(c.handlers) {
		c.handlers[c.index](c)
		c.index++
	}
}

func (c *Context) Abort() {
	c.index = len(c.handlers) // 直接把游标推到末尾，后续所有中间件和业务函数都不会再执行
}

func (c *Context) Status(code int) {
	if !c.written {
		c.StatusCode = code
		c.written = true
		c.W.WriteHeader(code)
	}
}

func (c *Context) Param(key string) string {
	for _, param := range c.params {
		if param.Key == key {
			return param.Value
		}
	}
	return ""
}

func (c *Context) Query(key string) string {
	return c.R.URL.Query().Get(key)
}

func (c *Context) BindJSON(dst any) error {
	err := json.NewDecoder(c.R.Body).Decode(dst)
	c.R.Body.Close()
	return err
}

func (c *Context) Set(key string, value any) {
	if c.keys == nil {
		c.keys = make(map[string]any)
	}
	c.keys[key] = value
}

func (c *Context) Get(key string) (any, bool) {
	if c.keys == nil {
		return nil, false
	}
	val, ok := c.keys[key]
	return val, ok
}

func (c *Context) String(code int, text string) {
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.Status(code)
	_, _ = c.W.Write([]byte(text))
}

func (c *Context) JSON(code int, obj any) {
	data, err := json.Marshal(obj)
	if err != nil {
		http.Error(c.W, err.Error(), http.StatusInternalServerError)
		return
	}
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.Status(code)
	_, _ = c.W.Write(data)
}
