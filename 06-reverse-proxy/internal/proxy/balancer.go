package proxy

import "sync"

type Balancer struct {
	mu       sync.Mutex
	backends []*Backend
	strategy LBStrategy
	rrCursor int // 普通轮询的游标位置
}

func NewBalancer(backends []*Backend, strategy LBStrategy) *Balancer {
	if strategy == "" {
		strategy = StrategyRoundRobin
	}
	return &Balancer{
		backends: backends,
		strategy: strategy,
	}
}

// Backends 返回节点列表副本，供健康检查器遍历巡检
func (lb *Balancer) Backends() []*Backend {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	out := make([]*Backend, len(lb.backends))
	copy(out, lb.backends)
	return out
}

func (lb *Balancer) Next(exclude map[*Backend]struct{}) *Backend {
	lb.mu.Lock()
	defer lb.mu.Unlock()

	if len(lb.backends) == 0 {
		return nil
	}
	switch lb.strategy {
	case StrategyWeighted:
		return lb.nextWeightedLocked(exclude)
	default:
		return lb.nextRoundRobinLocked(exclude)
	}
}

func (lb *Balancer) nextRoundRobinLocked(exclude map[*Backend]struct{}) *Backend {
	n := len(lb.backends)
	for i := 0; i < n; i++ {
		idx := (lb.rrCursor + i) % n
		cand := lb.backends[idx]
		if !cand.IsAlive() {
			continue
		}
		if _, skip := exclude[cand]; skip {
			continue
		}
		lb.rrCursor = (idx + 1) % n // 游标停在选中节点的下一个位置
		return cand
	}
	return nil
}

func (lb *Balancer) nextWeightedLocked(exclude map[*Backend]struct{}) *Backend {
	var best *Backend
	totalWeight := 0

	for _, cand := range lb.backends {
		if !cand.IsAlive() {
			continue
		}
		if _, skip := exclude[cand]; skip {
			continue
		}
		w := cand.Weight
		if w <= 0 {
			w = 1
		}
		cand.currentWeight += w
		totalWeight += w
		if best == nil || cand.currentWeight > best.currentWeight {
			best = cand
		}
	}

	if best == nil {
		return nil
	}
	best.currentWeight -= totalWeight
	return best
}
