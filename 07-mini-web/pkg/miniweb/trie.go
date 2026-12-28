package miniweb

import "strings"

type node struct {
	part     string           // 当前段文本，如 "users"、":id"、"*filepath"
	children map[string]*node // 静态子节点：O(1) 哈希直达！
	param    *node            // 参数子节点（同一层级最多 1 个，如 :id）
	wild     *node            // 通配符子节点（同一层级最多 1 个，如 *filepath）
	handlers []HandlerFunc    // 非 nil 表示该节点是一条已注册路由的终点
	fullPath string           // 完整路由模板，如 "/users/:id"
}

func splitPattern(pattern string) []string {
	raw := strings.Split(pattern, "/")
	parts := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

func newNode(part string) *node {
	return &node{
		part:     part,
		children: make(map[string]*node),
	}
}

func (n *node) insert(pattern string, handlers []HandlerFunc) {
	parts := splitPattern(pattern)
	curr := n

	for i, part := range parts {
		switch part[0] {
		case ':':
			if len(part) == 1 {
				panic("miniweb: param name cannot be empty in " + pattern)
			}
			if curr.param == nil {
				curr.param = newNode(part)
			} else if curr.param.part != part {
				panic("miniweb: param conflict: " + curr.param.part + " vs " + part)
			}
			curr = curr.param // ⚠️ 必须往下走一步

		case '*':
			if len(part) == 1 {
				panic("miniweb: wildcard name cannot be empty in " + pattern)
			}
			if i != len(parts)-1 {
				panic("miniweb: wildcard must be at the end of path: " + pattern)
			}
			if curr.wild == nil {
				curr.wild = newNode(part)
			} else if curr.wild.part != part {
				panic("miniweb: wildcard conflict: " + curr.wild.part + " vs " + part)
			}
			curr = curr.wild // ⚠️ 必须往下走一步

		default:
			if curr.children[part] == nil {
				curr.children[part] = newNode(part)
			}
			curr = curr.children[part]
		}
	}

	if curr.handlers != nil {
		panic("miniweb: duplicate route registered: " + pattern)
	}
	curr.handlers = handlers
	curr.fullPath = pattern
}

func (n *node) search(path string, params *[]Param) *node {
	parts := splitPattern(path)
	return match(n, parts, 0, params)
}

func match(curr *node, parts []string, depth int, params *[]Param) *node {
	if curr == nil {
		return nil
	}

	// 1. 走到路径末尾：必须有 handlers 才算命中（或者允许 /static/*fp 匹配 /static/）
	if depth == len(parts) {
		if curr.handlers != nil {
			return curr
		}
		if curr.wild != nil && curr.wild.handlers != nil {
			*params = append(*params, Param{Key: curr.wild.part[1:], Value: ""})
			return curr.wild
		}
		return nil
	}

	// 2. 优先级 1：静态精准匹配（失败不直接 return，允许回溯去试 :param / *wild）
	if child := curr.children[parts[depth]]; child != nil {
		if found := match(child, parts, depth+1, params); found != nil {
			return found
		}
	}

	// 3. 优先级 2：参数匹配（带回溯还原）
	if curr.param != nil {
		oldLen := len(*params)
		*params = append(*params, Param{Key: curr.param.part[1:], Value: parts[depth]})
		if found := match(curr.param, parts, depth+1, params); found != nil {
			return found
		}
		*params = (*params)[:oldLen] // 死胡同，吐出刚才试探的参数
	}

	// 4. 优先级 3：通配符兜底吃掉剩余所有路径
	if curr.wild != nil && curr.wild.handlers != nil {
		*params = append(*params, Param{
			Key:   curr.wild.part[1:],
			Value: strings.Join(parts[depth:], "/"),
		})
		return curr.wild
	}

	return nil
}
