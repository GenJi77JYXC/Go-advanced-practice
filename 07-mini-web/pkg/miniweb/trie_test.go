package miniweb

import (
	"reflect"
	"testing"
)

func dummyHandler(tag string, hit *string) []HandlerFunc {
	return []HandlerFunc{
		func(c *Context) {
			*hit = tag
		},
	}
}

func assertPanics(t *testing.T, name string, fn func()) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Errorf("expected panic for %s, but did not panic", name)
			}
		}()
		fn()
	})
}

func TestTrie_StaticAndRootRoutes(t *testing.T) {
	root := newNode("")
	var hit string

	root.insert("/", dummyHandler("root", &hit))
	root.insert("/healthz", dummyHandler("healthz", &hit))
	root.insert("/api/v1/users", dummyHandler("users", &hit))

	tests := []struct {
		path     string
		wantHit  string
		wantPath string
		found    bool
	}{
		{"/", "root", "/", true},
		{"/healthz", "healthz", "/healthz", true},
		{"/api/v1/users", "users", "/api/v1/users", true},
		{"/api/v1/users/", "users", "/api/v1/users", true}, // 尾部斜杠兼容
		{"/api/v1", "", "", false},                         // 中间节点无 handler，必须返回 nil
		{"/api", "", "", false},
		{"/not-found", "", "", false},
	}

	for _, tc := range tests {
		var params []Param
		hit = ""
		n := root.search(tc.path, &params)
		if (n != nil) != tc.found {
			t.Fatalf("search(%q) found=%v, want %v", tc.path, n != nil, tc.found)
		}
		if tc.found {
			n.handlers[0](nil)
			if hit != tc.wantHit || n.fullPath != tc.wantPath {
				t.Errorf("search(%q) got (%q, %q), want (%q, %q)", tc.path, hit, n.fullPath, tc.wantHit, tc.wantPath)
			}
		}
	}
}

func TestTrie_ParamsAndWildcard(t *testing.T) {
	root := newNode("")
	var hit string

	root.insert("/users/:id", dummyHandler("user-detail", &hit))
	root.insert("/users/:id/orders/:oid", dummyHandler("order-detail", &hit))
	root.insert("/static/*filepath", dummyHandler("static", &hit))

	tests := []struct {
		path       string
		wantHit    string
		wantParams []Param
		found      bool
	}{
		{
			path:       "/users/42",
			wantHit:    "user-detail",
			wantParams: []Param{{Key: "id", Value: "42"}},
			found:      true,
		},
		{
			path:       "/users/42/orders/99",
			wantHit:    "order-detail",
			wantParams: []Param{{Key: "id", Value: "42"}, {Key: "oid", Value: "99"}},
			found:      true,
		},
		{
			path:       "/static/js/app.min.js",
			wantHit:    "static",
			wantParams: []Param{{Key: "filepath", Value: "js/app.min.js"}},
			found:      true,
		},
		{
			path:       "/static/",
			wantHit:    "static",
			wantParams: []Param{{Key: "filepath", Value: ""}},
			found:      true,
		},
		{
			path:  "/users", // 中间节点未注册
			found: false,
		},
	}

	for _, tc := range tests {
		var params []Param
		hit = ""
		n := root.search(tc.path, &params)
		if (n != nil) != tc.found {
			t.Fatalf("search(%q) found=%v, want %v", tc.path, n != nil, tc.found)
		}
		if tc.found {
			n.handlers[0](nil)
			if hit != tc.wantHit {
				t.Errorf("search(%q) hit=%q, want %q", tc.path, hit, tc.wantHit)
			}
			if !reflect.DeepEqual(params, tc.wantParams) {
				t.Errorf("search(%q) params=%+v, want %+v", tc.path, params, tc.wantParams)
			}
		}
	}
}

func TestTrie_PriorityAndBacktracking(t *testing.T) {
	root := newNode("")
	var hit string

	root.insert("/users/:id/settings", dummyHandler("user-settings", &hit))
	root.insert("/users/profile", dummyHandler("static-profile", &hit))
	root.insert("/files/:name", dummyHandler("file-param", &hit))
	root.insert("/files/*path", dummyHandler("file-wild", &hit))

	tests := []struct {
		path       string
		wantHit    string
		wantParams []Param
	}{
		// 静态优先于参数
		{
			path:       "/users/profile",
			wantHit:    "static-profile",
			wantParams: nil,
		},
		// 回溯测试：先撞静态 profile 发现后面没 settings，回溯改走 :id="profile" 匹配成功！
		{
			path:       "/users/profile/settings",
			wantHit:    "user-settings",
			wantParams: []Param{{Key: "id", Value: "profile"}},
		},
		// 参数优先于通配符
		{
			path:       "/files/logo.png",
			wantHit:    "file-param",
			wantParams: []Param{{Key: "name", Value: "logo.png"}},
		},
		// 多段路径退化到通配符
		{
			path:       "/files/a/b/logo.png",
			wantHit:    "file-wild",
			wantParams: []Param{{Key: "path", Value: "a/b/logo.png"}},
		},
	}

	for _, tc := range tests {
		var params []Param
		hit = ""
		n := root.search(tc.path, &params)
		if n == nil {
			t.Fatalf("search(%q) returned nil", tc.path)
		}
		n.handlers[0](nil)
		if hit != tc.wantHit {
			t.Errorf("search(%q) hit=%q, want %q", tc.path, hit, tc.wantHit)
		}
		if !reflect.DeepEqual(params, tc.wantParams) {
			t.Errorf("search(%q) params=%+v, want %+v", tc.path, params, tc.wantParams)
		}
	}
}

func TestTrie_ParamReuseAndConflicts(t *testing.T) {
	// 1. 同一层级共享同名 :id 不算冲突，应正常注册与匹配
	root := newNode("")
	var hit string
	root.insert("/users/:id/posts", dummyHandler("posts", &hit))
	root.insert("/users/:id/comments", dummyHandler("comments", &hit))

	var params []Param
	if n := root.search("/users/7/comments", &params); n == nil || n.fullPath != "/users/:id/comments" {
		t.Fatalf("shared param route failed, got %+v", n)
	}

	// 2. 冲突与非法路由应在注册期立刻 panic
	assertPanics(t, "duplicate route", func() {
		r := newNode("")
		r.insert("/ping", dummyHandler("1", &hit))
		r.insert("/ping", dummyHandler("2", &hit))
	})
	assertPanics(t, "param conflict :id vs :name", func() {
		r := newNode("")
		r.insert("/users/:id", dummyHandler("1", &hit))
		r.insert("/users/:name", dummyHandler("2", &hit))
	})
	assertPanics(t, "wildcard conflict *a vs *b", func() {
		r := newNode("")
		r.insert("/static/*a", dummyHandler("1", &hit))
		r.insert("/static/*b", dummyHandler("2", &hit))
	})
	assertPanics(t, "wildcard not at end", func() {
		r := newNode("")
		r.insert("/static/*fp/edit", dummyHandler("1", &hit))
	})
	assertPanics(t, "empty param name", func() {
		r := newNode("")
		r.insert("/users/:", dummyHandler("1", &hit))
	})
	assertPanics(t, "empty wildcard name", func() {
		r := newNode("")
		r.insert("/static/*", dummyHandler("1", &hit))
	})
}
