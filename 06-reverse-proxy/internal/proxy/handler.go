package proxy

import (
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var hopHeaders = []string{
	"Connection",
	"Proxy-Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Transfer-Encoding",
	"Te",
	"Trailer",
	"Upgrade",
}

type Gateway struct {
	lb         *Balancer
	transport  *http.Transport
	bufPool    sync.Pool
	maxRetries int
	logf       func(string, ...any)
}

func NewGateway(lb *Balancer, cfg Config) *Gateway {
	cfg.normalize()

	return &Gateway{
		lb: lb,
		transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   cfg.DialTimeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: cfg.ResponseHeaderTimeout,
			MaxIdleConnsPerHost:   32,
		},
		bufPool: sync.Pool{ // 类型直接写 sync.Pool 即可，不用加 *
			New: func() any {
				b := make([]byte, 32*1024)
				return &b // 存切片指针 *[]byte，避免接口装箱分配内存
			},
		},
		maxRetries: cfg.MaxRetries,
		logf:       cfg.Logf,
	}
}

func (g *Gateway) CloseIdleConnections() {
	g.transport.CloseIdleConnections()
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	canRetry := r.Body == nil || r.Body == http.NoBody
	maxAttempts := 1
	if canRetry && g.maxRetries > 0 {
		maxAttempts += g.maxRetries
	}

	var tried map[*Backend]struct{}
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		// 1. 直接向负载均衡器要一个可用节点（自动跳过 tried 里试过的节点）
		target := g.lb.Next(tried)
		if target == nil {
			if len(tried) == 0 {
				http.Error(w, "service unavailable: no healthy backend", http.StatusServiceUnavailable)
			} else {
				g.logf("[proxy] all upstream attempts failed: %v", lastErr)
				http.Error(w, "bad gateway", http.StatusBadGateway)
			}
			return
		}

		// 2. 构造发往后端的请求（重写 URL、清逐跳头、加 X-Forwarded-*）
		outReq := buildOutboundRequest(r, target.URL)

		// 3. 用 RoundTrip 发请求（绝不用 Client.Do，防止代理自己吞掉 302 重定向）
		resp, err := g.transport.RoundTrip(outReq)
		if err != nil {
			if r.Context().Err() != nil {
				return // 下游客户端自己断开了，直接撤退不重试
			}
			lastErr = err
			if tried == nil {
				tried = make(map[*Backend]struct{})
			}
			tried[target] = struct{}{} // 拉黑本次尝试，下一轮换另一台节点重试
			continue
		}

		// 4. 成功拿到后端响应：流式写回客户端并结束
		g.copyResponse(w, resp)
		return
	}

	g.logf("[proxy] upstream exhausted: %v", lastErr)
	http.Error(w, "bad gateway", http.StatusBadGateway)
}

func buildOutboundRequest(r *http.Request, target *url.URL) *http.Request {
	outReq := r.Clone(r.Context())

	outReq.URL.Scheme = target.Scheme
	outReq.URL.Host = target.Host
	outReq.URL.Path = singleJoiningSlash(target.Path, r.URL.Path)
	outReq.URL.RawPath = ""
	outReq.RequestURI = "" // ⚠️ Transport.RoundTrip 强制要求此字段为空
	outReq.Host = target.Host

	removeHopByHopHeaders(outReq.Header)

	if clientIP, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if prior := outReq.Header.Values("X-Forwarded-For"); len(prior) > 0 {
			clientIP = strings.Join(prior, ", ") + ", " + clientIP
		}
		outReq.Header.Set("X-Forwarded-For", clientIP)
	}
	if r.Host != "" {
		outReq.Header.Set("X-Forwarded-Host", r.Host)
	}
	if r.TLS != nil {
		outReq.Header.Set("X-Forwarded-Proto", "https")
	} else {
		outReq.Header.Set("X-Forwarded-Proto", "http")
	}

	return outReq
}

func (g *Gateway) copyResponse(w http.ResponseWriter, resp *http.Response) {
	defer resp.Body.Close()
	removeHopByHopHeaders(resp.Header)

	for k, vv := range resp.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode) // ⚠️ 必须先复制完 Header 再调 WriteHeader

	bp := g.bufPool.Get().(*[]byte)
	defer g.bufPool.Put(bp)
	_, _ = io.CopyBuffer(w, resp.Body, *bp)
}

func removeHopByHopHeaders(h http.Header) {
	// 先删掉 Connection 头里额外点名的自定义逐跳头
	for _, f := range h.Values("Connection") {
		for _, sf := range strings.Split(f, ",") {
			if sf = strings.TrimSpace(sf); sf != "" {
				h.Del(sf)
			}
		}
	}
	for _, key := range hopHeaders {
		h.Del(key)
	}
}

func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	}
	return a + b
}
