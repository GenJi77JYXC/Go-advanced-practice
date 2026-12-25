package scanner

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"
)

func scanPort(ctx context.Context, ip string, port int, timeout time.Duration, grabBanner bool) (Result, bool) {
	// 1. 用 JoinHostPort 拼接地址，这样将来支持 IPv6 时会自动变成 [::1]:80，比 Sprintf 更稳
	addr := net.JoinHostPort(ip, strconv.Itoa(port))

	// 2. 使用 Dialer.DialContext，既能控制单次超时，又能响应外部 Ctrl+C 取消
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return Result{}, false
	}
	// 3. 拿到连接第一件事：defer Close()，绝不泄漏文件描述符！
	defer conn.Close()

	res := Result{
		IP:   ip,
		Port: port,
	}
	if grabBanner {
		res.Banner = fetchBanner(conn, timeout)
	}
	res.Service = detectService(port, res.Banner)
	return res, true
}

func fetchBanner(conn net.Conn, timeout time.Duration) string {
	buf := make([]byte, 512) // Banner 只要前 512 字节够辨识即可，省内存

	// 【第一阶段：被动读】给服务端一个短暂的读取截止时间（SetReadDeadline）
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	n, err := conn.Read(buf)
	if n > 0 { // 注意：Go 里 Read 可能同时返回 n > 0 和 io.EOF，所以要先判断 n > 0！
		return sanitizeBanner(string(buf[:n]))
	}

	// 【第二阶段：主动探针】如果是因为“读超时”，说明对方可能在等我们先说话（如 HTTP）
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		_ = conn.SetWriteDeadline(time.Now().Add(timeout))
		_, writeErr := conn.Write([]byte("HEAD / HTTP/1.0\r\n\r\n"))
		if writeErr == nil {
			_ = conn.SetReadDeadline(time.Now().Add(timeout))
			n, _ = conn.Read(buf)
			if n > 0 {
				return sanitizeBanner(string(buf[:n]))
			}
		}
	}

	return ""
}

func sanitizeBanner(s string) string {
	// 1. 只取第一行（可选：如果你想看多行信息，就把 \n 换成空格，跳过这两行）
	if idx := strings.IndexByte(s, '\n'); idx != -1 {
		s = s[:idx]
	}

	// 2. 用 strings.Map 过滤掉 \r 和所有二进制不可见控制字符
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\t' {
			return ' ' // 制表符/回车换成空格
		}
		if !unicode.IsPrint(r) {
			return -1 // 返回 -1 表示直接丢弃该字符（如 \x00 等二进制垃圾）
		}
		return r
	}, s)

	cleaned = strings.TrimSpace(cleaned)

	// 3. 截断过长的 Banner，防止破坏输出排版
	const maxLen = 80
	if len(cleaned) > maxLen {
		return cleaned[:maxLen] + "..."
	}
	return cleaned
}

// 包级变量：只初始化一次，避免扫描时重复分配内存
// 为什么 bannerRules 要用切片 []struct 而不是 map[string]string？因为 Go 遍历 Map 的顺序是随机的，万一某天两个关键词存在包含关系，切片能保证按你写的优先级从上往下匹配
type bannerRule struct {
	keyword string
	service string
}

// 1. 强特征前缀规则：响应开头必须是它（优先级最高，不会误伤正文内容）
var prefixRules = []bannerRule{
	{"ssh-", "ssh"},
	{"http/", "http"},
	{"-err ", "redis"},
	{"+pong", "redis"},
	{"rfb ", "vnc"},
}

// 2. 弱特征包含规则：关键字通常出现在版本号或状态码后面
var containsRules = []bannerRule{
	{"ftp", "ftp"},
	{"smtp", "smtp"},
	{"esmtp", "smtp"},
	{"mysql", "mysql"},
	{"mariadb", "mysql"},
}

var commonPorts = map[int]string{
	21:    "ftp",
	22:    "ssh",
	23:    "telnet",
	25:    "smtp",
	53:    "dns",
	80:    "http",
	110:   "pop3",
	143:   "imap",
	443:   "https",
	3306:  "mysql",
	5432:  "postgresql",
	6379:  "redis",
	8080:  "http-alt",
	27017: "mongodb",
}

func detectService(port int, banner string) string {
	if banner != "" {
		lower := strings.ToLower(strings.TrimSpace(banner))

		// 第一阶梯：先跑前缀匹配（HasPrefix）
		for _, rule := range prefixRules {
			if strings.HasPrefix(lower, rule.keyword) {
				return rule.service
			}
		}

		// 第二阶梯：前缀没命中，再跑包含匹配（Contains）
		for _, rule := range containsRules {
			if strings.Contains(lower, rule.keyword) {
				return rule.service
			}
		}
	}

	// 第三阶梯：兜底查常见端口表
	if svc, ok := commonPorts[port]; ok {
		return svc
	}
	return "unknown"
}
