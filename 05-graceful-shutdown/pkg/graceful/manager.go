package graceful

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"sync"
)

type namedHook struct {
	name string
	fn   Hook
}

type Manager struct {
	cfg    Config
	mu     sync.Mutex
	hooks  map[Stage][]namedHook
	closed bool
}

func NewManager(cfg Config) *Manager {
	cfg.normalize()
	return &Manager{
		cfg:   cfg,
		hooks: make(map[Stage][]namedHook),
	}
}

// AddHook 向指定阶段注册清理回调
func (m *Manager) AddHook(stage Stage, name string, fn Hook) {
	if fn == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.hooks[stage] = append(m.hooks[stage], namedHook{name: name, fn: fn})
}

// AddServer 注册支持 Shutdown(ctx) 的流量入口服务（如 *http.Server）
func (m *Manager) AddServer(name string, srv Server) {
	if srv == nil {
		return
	}
	m.AddHook(StageIngress, name, srv.Shutdown)
}

// AddWorker 注册后台任务停止逻辑
func (m *Manager) AddWorker(name string, fn Hook) {
	m.AddHook(StageWorker, name, fn)
}

// AddCloser 注册底层资源（如数据库连接池、*os.File），将在最后阶段按逆序关闭
func (m *Manager) AddCloser(name string, closer io.Closer) {
	if closer == nil {
		return
	}
	m.AddHook(StageResource, name, func(ctx context.Context) error {
		return closer.Close()
	})
}

// Run 阻塞运行服务并监听系统信号，支持首次优雅停机、超时兜底与二次信号强退。
// startFn 可传 nil（若你已在外部自行启动了 Server/Worker）。
func (m *Manager) Run(parentCtx context.Context, startFn func(ctx context.Context) error) error {
	if parentCtx == nil {
		parentCtx = context.Background()
	}

	// 缓冲设为 2，确保连续按两次 Ctrl+C 不会丢失第二次信号
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, m.cfg.Signals...)
	defer signal.Stop(sigCh)

	return m.runWithSignals(parentCtx, sigCh, startFn)
}

func (m *Manager) runWithSignals(parentCtx context.Context, sigCh <-chan os.Signal, startFn func(ctx context.Context) error) error {
	appCtx, cancelApp := context.WithCancel(parentCtx)
	defer cancelApp()

	// 若 startFn 为 nil，startErrCh 保持为 nil；在 Go 的 select 中读 nil channel 会被自动禁用，非常优雅
	var startErrCh chan error
	if startFn != nil {
		startErrCh = make(chan error, 1) // 缓冲为 1，防止停机时启动协程写阻塞泄漏
		go func() {
			startErrCh <- startFn(appCtx)
		}()
	}

	// 第一阶段：等待停机触发源（信号 / 外部取消 / startFn 自己退出）
	var startErr error
	select {
	case sig := <-sigCh:
		m.cfg.Logf("[graceful] received signal %v, starting graceful shutdown (timeout=%s)...", sig, m.cfg.ShutdownTimeout)
	case <-parentCtx.Done():
		m.cfg.Logf("[graceful] context canceled, starting graceful shutdown (timeout=%s)...", m.cfg.ShutdownTimeout)
	case startErr = <-startErrCh:
		m.cfg.Logf("[graceful] main runner exited (err=%v), cleaning up...", startErr)
	}

	// 通知所有监听 appCtx 的协程开始撤退
	cancelApp()

	// 第二阶段：带总超时的分阶段停机，并持续监听第二次强退信号
	shutdownCtx, cancelTimeout := context.WithTimeout(context.Background(), m.cfg.ShutdownTimeout)
	defer cancelTimeout()

	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- m.Shutdown(shutdownCtx)
	}()

	select {
	case shutdownErr := <-shutdownDone:
		return errors.Join(startErr, shutdownErr)
	case <-shutdownCtx.Done():
		m.cfg.Logf("[graceful] %v", ErrShutdownTimeout)
		return errors.Join(startErr, ErrShutdownTimeout)
	case sig2 := <-sigCh:
		m.cfg.Logf("[graceful] received second signal %v, forcing exit!", sig2)
		return errors.Join(startErr, ErrForceShutdown)
	}
}

// Shutdown 按 StageIngress(并发) -> StageWorker(并发) -> StageResource(逆序LIFO) 顺序执行所有清理钩子
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	ingress := slices.Clone(m.hooks[StageIngress])
	workers := slices.Clone(m.hooks[StageWorker])
	resources := slices.Clone(m.hooks[StageResource])
	m.mu.Unlock()

	errIngress := m.runParallel(ctx, ingress)
	errWorkers := m.runParallel(ctx, workers)
	errResources := m.runSequentialLIFO(ctx, resources)

	return errors.Join(errIngress, errWorkers, errResources)
}

func (m *Manager) runParallel(ctx context.Context, hooks []namedHook) error {
	if len(hooks) == 0 {
		return nil
	}
	errs := make([]error, len(hooks))
	var wg sync.WaitGroup
	for i, h := range hooks {
		wg.Add(1)
		go func(idx int, hook namedHook) {
			defer wg.Done()
			errs[idx] = m.runHook(ctx, hook)
		}(i, h)
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (m *Manager) runSequentialLIFO(ctx context.Context, hooks []namedHook) error {
	if len(hooks) == 0 {
		return nil
	}
	var errs []error
	for i := len(hooks) - 1; i >= 0; i-- {
		if err := m.runHook(ctx, hooks[i]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) runHook(ctx context.Context, h namedHook) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("hook %q panicked: %v", h.name, r)
			m.cfg.Logf("[graceful] %v", err)
		}
	}()

	m.cfg.Logf("[graceful] stopping %s...", h.name)
	if err = h.fn(ctx); err != nil {
		return fmt.Errorf("hook %q failed: %w", h.name, err)
	}
	return nil
}
