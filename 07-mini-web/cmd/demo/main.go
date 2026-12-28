// Command demo runs the miniweb demonstration server.
package main

import (
	"log"
	"net/http"

	"github.com/GenJi77JYXC/Go-advanced-practice/07-mini-web/pkg/miniweb"
)

func tokenAuth() miniweb.HandlerFunc {
	return func(c *miniweb.Context) {
		if c.R.Header.Get("X-Token") != "secret" && c.Query("token") != "secret" {
			c.JSON(http.StatusUnauthorized, map[string]string{
				"error": "unauthorized: pass ?token=secret or X-Token header",
			})
			c.Abort()
			return
		}
		c.Set("operator", "admin")
		c.Next()
	}
}

func main() {
	r := miniweb.Default() // 自带 Logger + Recovery

	r.GET("/", func(c *miniweb.Context) {
		c.JSON(http.StatusOK, map[string]string{"message": "welcome to miniweb"})
	})

	// 通配符路由
	r.GET("/static/*filepath", func(c *miniweb.Context) {
		c.JSON(http.StatusOK, map[string]string{"filepath": c.Param("filepath")})
	})

	// 故意触发 Panic，验证 Recovery 中间件兜底返回 500 且服务不崩溃
	r.GET("/panic", func(c *miniweb.Context) {
		panic("demo unexpected error")
	})

	// 路由分组 + 鉴权中间件
	v1 := r.Group("/api/v1")
	v1.Use(tokenAuth())
	{
		v1.GET("/users/:id", func(c *miniweb.Context) {
			op, _ := c.Get("operator")
			c.JSON(http.StatusOK, map[string]any{
				"user_id":  c.Param("id"),
				"tab":      c.Query("tab"),
				"operator": op,
			})
		})

		v1.POST("/users", func(c *miniweb.Context) {
			var req struct {
				Name string `json:"name"`
			}
			if err := c.BindJSON(&req); err != nil {
				c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			c.JSON(http.StatusCreated, map[string]string{"created": req.Name})
		})
	}

	log.Println("miniweb demo listening on :8080")
	if err := r.Run(":8080"); err != nil {
		log.Fatal(err)
	}
}
