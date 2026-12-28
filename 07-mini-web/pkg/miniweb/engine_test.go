package miniweb

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestEngine_OnionMiddlewareOrderAndAbort(t *testing.T) {
	r := New()
	var trace []string

	r.Use(func(c *Context) {
		trace = append(trace, "global:before")
		c.Next()
		trace = append(trace, "global:after")
	})

	api := r.Group("/api")
	api.Use(func(c *Context) {
		trace = append(trace, "api:before")
		c.Next()
		trace = append(trace, "api:after")
	})
	api.GET("/ok", func(c *Context) {
		trace = append(trace, "handler:ok")
		c.String(http.StatusOK, "ok")
	})

	// 1. 验证完整洋葱执行顺序
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/ok", nil))
	wantTrace := []string{"global:before", "api:before", "handler:ok", "api:after", "global:after"}
	if w.Code != http.StatusOK || !reflect.DeepEqual(trace, wantTrace) {
		t.Fatalf("code=%d trace=%v, want 200 %v", w.Code, trace, wantTrace)
	}

	// 2. 验证 Abort() 截断后不再进入后续 handler，但外层洋葱依然正常收尾
	handlerCalled := false
	auth := r.Group("/auth")
	auth.Use(func(c *Context) {
		if c.Query("token") != "secret" {
			trace = append(trace, "auth:abort")
			c.JSON(http.StatusUnauthorized, map[string]string{"err": "unauthorized"})
			c.Abort()
			return
		}
		c.Next()
	})
	auth.GET("/me", func(c *Context) {
		handlerCalled = true
		c.String(http.StatusOK, "me")
	})

	trace = nil
	wAbort := httptest.NewRecorder()
	r.ServeHTTP(wAbort, httptest.NewRequest(http.MethodGet, "/auth/me", nil))
	if wAbort.Code != http.StatusUnauthorized || handlerCalled {
		t.Fatalf("expected 401 and handler skipped, got code=%d handlerCalled=%v", wAbort.Code, handlerCalled)
	}
	if !reflect.DeepEqual(trace, []string{"global:before", "auth:abort", "global:after"}) {
		t.Errorf("abort trace = %v", trace)
	}

	// 3. 带正确 token 放行
	wPass := httptest.NewRecorder()
	r.ServeHTTP(wPass, httptest.NewRequest(http.MethodGet, "/auth/me?token=secret", nil))
	if wPass.Code != http.StatusOK || !handlerCalled {
		t.Errorf("expected 200 and handler called, got code=%d handlerCalled=%v", wPass.Code, handlerCalled)
	}
}

func TestEngine_GroupIsolationAndNestedPrefix(t *testing.T) {
	r := New()
	r.Use(func(c *Context) {
		c.Set("root", true)
		c.Next()
	})

	// 并列创建两个子分组，验证 slices.Clone 隔离了中间件切片不会互相污染
	g1 := r.Group("/a")
	g1.Use(func(c *Context) {
		c.Set("group", "a")
		c.Next()
	})

	g2 := r.Group("/b")
	g2.Use(func(c *Context) {
		c.Set("group", "b")
		c.Next()
	})

	v1 := g1.Group("/v1")
	v1.GET("/ping", func(c *Context) {
		grp, _ := c.Get("group")
		_, hasRoot := c.Get("root")
		c.String(http.StatusOK, fmt.Sprintf("root=%v,group=%v", hasRoot, grp))
	})

	g2.GET("/ping", func(c *Context) {
		grp, _ := c.Get("group")
		c.String(http.StatusOK, fmt.Sprintf("group=%v", grp))
	})

	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, httptest.NewRequest(http.MethodGet, "/a/v1/ping", nil))
	if w1.Body.String() != "root=true,group=a" {
		t.Errorf("/a/v1/ping got %q", w1.Body.String())
	}

	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/b/ping", nil))
	if w2.Body.String() != "group=b" {
		t.Errorf("/b/ping got %q", w2.Body.String())
	}
}

func TestEngine_ParamsQueryBindJSONAndHeaders(t *testing.T) {
	r := New()
	r.POST("/users/:id/note", func(c *Context) {
		var body struct {
			Title string `json:"title"`
		}
		if err := c.BindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"err": err.Error()})
			return
		}
		c.JSON(http.StatusCreated, map[string]string{
			"id":    c.Param("id"),
			"lang":  c.Query("lang"),
			"title": body.Title,
		})
	})

	req := httptest.NewRequest(http.MethodPost, "/users/99/note?lang=zh", bytes.NewBufferString(`{"title":"hello-go"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}

	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response failed: %v", err)
	}
	if got["id"] != "99" || got["lang"] != "zh" || got["title"] != "hello-go" {
		t.Errorf("unexpected response JSON: %+v", got)
	}
}

func TestEngine_RecoveryAnd404Logger(t *testing.T) {
	var logs []string
	r := New()
	r.Use(LoggerWithFunc(func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}), Recovery())

	r.GET("/boom", func(c *Context) {
		panic("something exploded")
	})

	// 1. Panic 应被 Recovery 兜住返回 500，且外层 Logger 记录 500
	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if w1.Code != http.StatusInternalServerError {
		t.Errorf("panic status = %d, want 500", w1.Code)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "500") {
		t.Errorf("expected logger to record 500, got %v", logs)
	}

	// 2. 404 请求也应经过 Logger
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/missing", nil))
	if w2.Code != http.StatusNotFound {
		t.Errorf("not found status = %d, want 404", w2.Code)
	}
	if len(logs) != 2 || !strings.Contains(logs[1], "404") {
		t.Errorf("expected logger to record 404, got %v", logs)
	}
}

func TestEngine_ConcurrentPoolIsolation(t *testing.T) {
	r := New()
	r.Use(func(c *Context) {
		c.Set("uid", c.Param("id"))
		c.Next()
	})
	r.GET("/items/:id", func(c *Context) {
		uid, ok := c.Get("uid")
		if !ok {
			c.String(http.StatusInternalServerError, "missing uid")
			return
		}
		c.String(http.StatusOK, fmt.Sprintf("%s:%v", c.Param("id"), uid))
	})

	// 20 协程并发请求不同 :id，验证 sync.Pool 复用 Context 绝不发生参数/Keys 串数据
	var wg sync.WaitGroup
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			want := fmt.Sprintf("%d:%d", id, id)
			for i := 0; i < 50; i++ {
				req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/items/%d", id), nil)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				if w.Code != http.StatusOK || w.Body.String() != want {
					t.Errorf("pool cross-talk! got (%d, %q), want (200, %q)", w.Code, w.Body.String(), want)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

// discardResponseWriter 用于基准测试，剥离 httptest.Recorder 的内存分配噪音，真实测量框架本身开销
type discardResponseWriter struct {
	header http.Header
}

func (d *discardResponseWriter) Header() http.Header         { return d.header }
func (d *discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d *discardResponseWriter) WriteHeader(int)             {}

func BenchmarkEngine_ParamRouteWithPool(b *testing.B) {
	r := New()
	r.GET("/users/:id/profile", func(c *Context) {
		_ = c.Param("id")
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/users/42/profile", nil)
	rw := &discardResponseWriter{header: make(http.Header)}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.ServeHTTP(rw, req)
	}
}
