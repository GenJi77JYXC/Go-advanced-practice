package parser

import (
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

func ParseTargets(expr string) ([]string, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, errors.New("targets is null")
	}

	targets := strings.Split(expr, ",")

	res := make([]string, 0, len(targets))
	seen := make(map[string]struct{}) // 用于去重
	var invalidErrs []error

	// 小闭包：方便统一往 res 里去重添加 IP
	addIPs := func(ips ...string) {
		for _, ip := range ips {
			if _, ok := seen[ip]; !ok {
				seen[ip] = struct{}{}
				res = append(res, ip)
			}
		}
	}

	for _, target := range targets {
		target = strings.TrimSpace(target)
		if target == "" {
			invalidErrs = append(invalidErrs, fmt.Errorf("invalid target: %q", target))
			continue
		}
		// 1. 尝试按 CIDR 解析
		if _, ipNet, err := net.ParseCIDR(target); err == nil {
			// 说明是合法网段，进入“网段展开”逻辑
			ips, err := expandCIDR(ipNet)
			if err != nil {
				invalidErrs = append(invalidErrs, fmt.Errorf("invalid cidr: %q", target))
			} else {
				addIPs(ips...)
			}
			continue
		}
		// 2. 尝试按单个 IP 解析
		if ip := net.ParseIP(target); ip != nil {
			// 说明是合法IP，进入“单个IP”逻辑
			addIPs(ip.String())
			continue
		}
		// 3. 尝试按域名解析
		if ips, err := net.LookupHost(target); err == nil && len(ips) > 0 {
			addIPs(ips...)
			continue
		}
		// 4. 走到这里说明全都不合法
		invalidErrs = append(invalidErrs, fmt.Errorf("invalid target: %q", target))
	}

	// 函数末尾：非法项通过 error 汇总告知调用方，合法目标照常返回
	if len(res) == 0 {
		res = nil
	}
	return res, errors.Join(invalidErrs...)
}

func ParsePorts(expr string) ([]int, error) {
	// 1、判空 & 准备去重容器
	if strings.TrimSpace(expr) == "" {
		return nil, errors.New("ports is null")
	}
	portsSet := make(map[int]struct{})
	var invalidErrs []error
	// 2、按 “,” 分割
	portsString := strings.Split(expr, ",")
	// 3、判断这是“一段范围”还是”单个端口“，非法项跳过并汇总错误
	for _, v := range portsString {
		// 去除每段首尾空格
		v = strings.TrimSpace(v)
		if v == "" {
			invalidErrs = append(invalidErrs, fmt.Errorf("invalid port: %q", v))
			continue
		}
		if strings.Contains(v, "-") {
			parts := strings.Split(v, "-")
			if len(parts) != 2 {
				// 如果切出来不是 2 段（比如 "80-90-100"），记录错误并跳过
				invalidErrs = append(invalidErrs, fmt.Errorf("invalid port range: %q", v))
				continue
			}
			start, err := strconv.Atoi(strings.TrimSpace(parts[0]))
			if err != nil {
				invalidErrs = append(invalidErrs, fmt.Errorf("invalid port range: %q", v))
				continue
			}
			end, err := strconv.Atoi(strings.TrimSpace(parts[1]))
			if err != nil {
				invalidErrs = append(invalidErrs, fmt.Errorf("invalid port range: %q", v))
				continue
			}
			if start < 1 || end > 65535 || start > end {
				invalidErrs = append(invalidErrs, fmt.Errorf("invalid port range: %q", v))
				continue
			}
			for p := start; p <= end; p++ {
				portsSet[p] = struct{}{}
			}
		} else {
			p, err := strconv.Atoi(v)
			if err != nil {
				invalidErrs = append(invalidErrs, fmt.Errorf("invalid port: %q", v))
				continue
			}
			if p < 1 || p > 65535 {
				invalidErrs = append(invalidErrs, fmt.Errorf("port out of range: %d", p))
				continue
			}
			portsSet[p] = struct{}{}
		}
	}
	// 4、把 Map 转回切片并排序
	res := make([]int, 0, len(portsSet))
	for p := range portsSet {
		res = append(res, p)
	}
	sort.Ints(res)
	if len(res) == 0 {
		res = nil
	}
	// 合法端口照常返回，非法项通过 error 汇总告知调用方
	return res, errors.Join(invalidErrs...)
}

// 辅助函数：专门负责把一个网段展开成 IP 字符串切片
func expandCIDR(ipNet *net.IPNet) ([]string, error) {
	// 1. 只处理 IPv4，防止误传 IPv6 导致循环天文数字次
	ip4 := ipNet.IP.To4()
	if ip4 == nil {
		return nil, fmt.Errorf("only ipv4 cidr is supported: %s", ipNet.String())
	}

	// 2. 安全限制（可选但推荐）：防止传入 0.0.0.0/0 导致死循环或内存爆炸
	ones, _ := ipNet.Mask.Size()
	if ones < 16 {
		return nil, fmt.Errorf("cidr mask too large (minimum /16): %s", ipNet.String())
	}

	// 3. 复制一份起始 IP（不能直接改 ipNet.IP，否则 Contains 判断会失效）
	ip := make(net.IP, len(ip4))
	copy(ip, ip4)

	var ips []string
	for ; ipNet.Contains(ip); incIP(ip) {
		ips = append(ips, ip.String())
	}

	// 4. 如果是大于 2 个 IP 的网段（如 /24），去掉头部的网络地址和尾部的广播地址
	if len(ips) > 2 {
		ips = ips[1 : len(ips)-1]
	}
	return ips, nil
}

func incIP(ip net.IP) {
	for j := len(ip) - 1; j >= 0; j-- {
		ip[j]++
		if ip[j] > 0 { // 没发生 255->0 的溢出，说明不需要再往前进位了
			break
		}
	}
}
