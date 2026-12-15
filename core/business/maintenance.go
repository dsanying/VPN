package business

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- maintenance-cycle.ts 移植：宿主唤醒共用的 durable 节拍；页面读取绝不是唤醒 ----

// MaintenanceCycle：提交优先于网络工作——失败重启后不会反复锤 provider。
type MaintenanceCycle struct {
	store config.DocumentStore
	now   func() int64

	mu     sync.Mutex
	flying bool
	done   chan struct{}
	result int64
	err    error
}

func NewMaintenanceCycle(store config.DocumentStore, now func() int64) *MaintenanceCycle {
	if now == nil {
		now = nowMillis
	}
	return &MaintenanceCycle{store: store, now: now}
}

// RunDue：到期则执行 action；返回下次到期时间。未到期/不活跃短路。
func (m *MaintenanceCycle) RunDue(ctx context.Context, action func(ctx context.Context) error, active func() bool) (int64, error) {
	m.mu.Lock()
	if m.flying {
		done := m.done
		m.mu.Unlock()
		<-done
		return m.result, m.err
	}
	m.flying = true
	m.done = make(chan struct{})
	done := m.done
	m.mu.Unlock()

	go func() {
		defer close(done)
		result, err := m.runDue(ctx, action, active)
		m.mu.Lock()
		m.result = result
		m.err = err
		m.flying = false
		m.mu.Unlock()
	}()

	<-done
	return m.result, m.err
}

func (m *MaintenanceCycle) runDue(ctx context.Context, action func(ctx context.Context) error, active func() bool) (int64, error) {
	var attemptedAt int64
	hasAttempted := false
	content, found, err := m.store.ReadDocument("maintenance-cycle")
	if err != nil {
		return 0, err
	}
	if found {
		var saved map[string]any
		if json.Unmarshal([]byte(content), &saved) == nil {
			if asNum(saved["schema"]) == 1 {
				if raw, ok := saved["attemptedAt"].(float64); ok && raw >= 0 && raw == float64(int64(raw)) {
					attemptedAt = int64(raw)
					hasAttempted = true
				}
			}
		}
	}
	if active == nil {
		active = func() bool { return true }
	}
	current := m.now()
	if !active() {
		return current + BackgroundRefreshMs, nil
	}
	if hasAttempted && ObservationIsFresh(float64(attemptedAt), current) {
		return attemptedAt + BackgroundRefreshMs, nil
	}
	// 先提交回执再做网络工作——失败后重启不能反复锤 provider。
	raw, err := json.Marshal(map[string]any{"schema": 1, "attemptedAt": current})
	if err != nil {
		return 0, err
	}
	if err := m.store.WriteDocument("maintenance-cycle", string(raw)); err != nil {
		return 0, err
	}
	if !active() {
		return current + BackgroundRefreshMs, nil
	}
	if err := action(ctx); err != nil {
		return current + BackgroundRefreshMs, err
	}
	return current + BackgroundRefreshMs, nil
}
