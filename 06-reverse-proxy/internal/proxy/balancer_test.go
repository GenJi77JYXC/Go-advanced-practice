package proxy

import (
	"net/url"
	"reflect"
	"sync"
	"testing"
)

func mustBackend(raw string, weight int) *Backend {
	u, _ := url.Parse(raw)
	b := &Backend{URL: u, Weight: weight}
	b.SetAlive(true)
	return b
}

func TestBalancer_RoundRobin(t *testing.T) {
	a := mustBackend("http://127.0.0.1:9001", 1)
	b := mustBackend("http://127.0.0.1:9002", 1)
	c := mustBackend("http://127.0.0.1:9003", 1)

	lb := NewBalancer([]*Backend{a, b, c}, StrategyRoundRobin)

	// 1. 全存活时严格按 A -> B -> C 轮询
	var got []string
	for i := 0; i < 6; i++ {
		got = append(got, lb.Next(nil).URL.Port())
	}
	want := []string{"9001", "9002", "9003", "9001", "9002", "9003"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round robin = %v, want %v", got, want)
	}

	// 2. B 宕机后自动跳过 B
	b.SetAlive(false)
	got = nil
	for i := 0; i < 4; i++ {
		got = append(got, lb.Next(nil).URL.Port())
	}
	wantAfterDown := []string{"9001", "9003", "9001", "9003"}
	if !reflect.DeepEqual(got, wantAfterDown) {
		t.Errorf("after B down = %v, want %v", got, wantAfterDown)
	}

	// 3. 单次请求故障转移 exclude 跳过 A，应选中 C
	if picked := lb.Next(map[*Backend]struct{}{a: {}}); picked != c {
		t.Errorf("expected C when excluding A, got %v", picked)
	}

	// 4. 全挂时返回 nil
	a.SetAlive(false)
	c.SetAlive(false)
	if picked := lb.Next(nil); picked != nil {
		t.Errorf("expected nil when all down, got %v", picked)
	}
}

func TestBalancer_SmoothWeightedRoundRobin(t *testing.T) {
	a := mustBackend("http://127.0.0.1:9001", 5)
	b := mustBackend("http://127.0.0.1:9002", 1)
	c := mustBackend("http://127.0.0.1:9003", 1)

	lb := NewBalancer([]*Backend{a, b, c}, StrategyWeighted)

	// 权重 5:1:1 的一个周期（7次）必须是平滑交错序列：A, A, B, A, C, A, A
	var got []string
	for i := 0; i < 7; i++ {
		got = append(got, lb.Next(nil).URL.Port())
	}
	want := []string{"9001", "9001", "9002", "9001", "9003", "9001", "9001"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("smooth WRR sequence = %v, want %v", got, want)
	}
}

func TestBalancer_ConcurrentAccess(t *testing.T) {
	backends := []*Backend{
		mustBackend("http://127.0.0.1:9001", 3),
		mustBackend("http://127.0.0.1:9002", 2),
		mustBackend("http://127.0.0.1:9003", 1),
	}
	lb := NewBalancer(backends, StrategyWeighted)

	var wg sync.WaitGroup
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				_ = lb.Next(nil)
			}
		}()
	}
	// 并发切换节点存活状态，验证无竞态、无 Panic
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			backends[1].SetAlive(i%2 == 0)
		}
	}()
	wg.Wait()
}
