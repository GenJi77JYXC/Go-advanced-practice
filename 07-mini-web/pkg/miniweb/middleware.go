package miniweb

import (
	"log"
	"net/http"
	"runtime/debug"
	"time"
)

func Recovery() HandlerFunc {
	return func(c *Context) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[miniweb] panic recovered: %v\n%s", r, debug.Stack())
				if !c.written {
					c.JSON(http.StatusInternalServerError, map[string]string{
						"error": "internal server error",
					})
				}
				c.Abort()
			}
		}()
		c.Next()
	}
}

func Logger() HandlerFunc {
	return LoggerWithFunc(log.Printf)
}

func LoggerWithFunc(logf func(string, ...any)) HandlerFunc {
	return func(c *Context) {
		start := time.Now()
		c.Next()
		status := c.StatusCode
		if status == 0 {
			status = http.StatusOK
		}
		logf("[miniweb] %-6s %-20s -> %d (%s)",
			c.R.Method, c.R.URL.Path, status, time.Since(start).Round(time.Microsecond))
	}
}
