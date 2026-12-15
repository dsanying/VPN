package business

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- portable-node-measurements.ts 移植：先持久化后发布；编辑/删除使在飞结果按指纹作废 ----
//
// 铁律：测速经代理真实请求——NodeProbe.Measure 必须穿过该确切节点发完整 TLS 验证
//  HTTP 请求（独立于当前选中出口）。业务层只编排；真假由宿主实现约束，接口文档即契约。

// DefaultSpeedTestTarget：speed-test.ts DEFAULT_SPEED_TEST_URL。
const DefaultSpeedTestTarget = "https://www.gstatic.com/generate_204"

// NodeProbe：穿过确切节点的真实测量原语（宿主实现：编译单节点拨号配置 → 内核探针）。
type NodeProbe interface {
	Measure(ctx context.Context, node map[string]any, target string) (*NodeObservation, error)
}

// NodeMeasurementEvents：进度/结果通知。
type NodeMeasurementEvents struct {
	Progress func(value NodeProbeProgress)
	Result   func(serverID string, value *NodeObservation)
}

type NodeProbeProgress struct {
	Tested    int      `json:"tested"`
	OK        int      `json:"ok"`
	Total     int      `json:"total"`
	ServerIDs []string `json:"serverIds"`
	Active    bool     `json:"active"`
}

// SpeedTestInvokeResult：speed-test.ts SpeedTestInvokeResult。
type SpeedTestInvokeResult struct {
	Results    map[string]float64          `json:"results"`
	Outcome    string                      `json:"outcome"` // completed | interrupted
	NotInPool  []string                    `json:"notInPool"`
	TSNotReady []string                    `json:"tsNotReady"`
	Details    map[string]*NodeProbeDetail `json:"details"`
}

// validNodeObservation： latency -1 或非负；testedAt 非负；detail.entry.status 枚举。
func validNodeObservation(value any) bool {
	m, ok := asMap(value)
	if !ok {
		return false
	}
	latency, latencyOK := m["latency"].(float64)
	testedAt, testedOK := m["testedAt"].(float64)
	detail, detailOK := asMap(m["detail"])
	if !latencyOK || !(latency == -1 || latency >= 0) || !testedOK || testedAt < 0 || !detailOK {
		return false
	}
	entry, entryOK := asMap(detail["entry"])
	if !entryOK {
		return false
	}
	switch asStr(entry["status"]) {
	case "ok", "failed", "timeout", "unavailable", "unsupported":
		return true
	}
	return false
}

// observationToMap：持久化/比较统一走 JSON 文档形态。
func observationToMap(value *NodeObservation) (map[string]any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func mapToObservation(value any) *NodeObservation {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var out NodeObservation
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return &out
}

type nodeTestFlight struct {
	done   chan struct{}
	result *SpeedTestInvokeResult
	err    error
}

// NodeMeasurements：节点延迟测量编排（并发上限 + 指纹对账 + 飞行去重）。
type NodeMeasurements struct {
	config      *config.ConfigRepository
	probe       NodeProbe
	events      NodeMeasurementEvents
	records     *MeasurementRepository
	concurrency int

	mu      sync.Mutex
	flights map[string]*nodeTestFlight
	cancel  context.CancelFunc
	ctx     context.Context
	closed  bool
	// runMu：tail 串行链——测量轮次整体串行（TS this.tail 语义）。
	runMu sync.Mutex
}

func NewNodeMeasurements(
	repository *config.ConfigRepository,
	store config.DocumentStore,
	probe NodeProbe,
	events NodeMeasurementEvents,
	concurrency int,
) (*NodeMeasurements, error) {
	if concurrency < 1 || concurrency > 16 {
		return nil, errors.New("Invalid probe concurrency")
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &NodeMeasurements{
		config:      repository,
		probe:       probe,
		events:      events,
		concurrency: concurrency,
		flights:     map[string]*nodeTestFlight{},
		ctx:         ctx,
		cancel:      cancel,
	}
	m.records = NewMeasurementRepository(store, "node-measurements", func() (map[string]string, error) {
		saved, err := repository.Read()
		if err != nil {
			return nil, err
		}
		out := map[string]string{}
		for _, node := range serverList(saved) {
			out[asStr(node["id"])] = sha256Hex(NodeMeasurementIdentity(node, DefaultSpeedTestTarget))
		}
		return out, nil
	}, validNodeObservation)
	return m, nil
}

// Read：读持久化测量（读路径即身份对账清洗）。
func (m *NodeMeasurements) Read() (map[string]*NodeObservation, error) {
	records, err := m.records.Read()
	if err != nil {
		return nil, err
	}
	out := map[string]*NodeObservation{}
	for id, record := range records {
		if value := mapToObservation(record.Value); value != nil {
			out[id] = value
		}
	}
	return out, nil
}

// Test：测量指定节点（缺省全部）。ids 非法（空/重复/不存在）→ 报错。
func (m *NodeMeasurements) Test(ids []string) (*SpeedTestInvokeResult, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errors.New("Measurements are closed")
	}
	m.mu.Unlock()

	saved, err := m.config.Read()
	if err != nil {
		return nil, err
	}
	selected := map[string]bool{}
	if ids == nil {
		for _, node := range serverList(saved) {
			selected[asStr(node["id"])] = true
		}
	} else {
		for _, id := range ids {
			selected[id] = true
		}
		if len(ids) == 0 || len(selected) != len(ids) {
			return nil, errors.New("Invalid measurement scope")
		}
		for _, id := range ids {
			if findServer(saved, id) == nil {
				return nil, errors.New("Invalid measurement scope")
			}
		}
	}
	var nodes []map[string]any
	fingerprints := map[string]string{}
	for _, node := range serverList(saved) {
		id := asStr(node["id"])
		if selected[id] {
			nodes = append(nodes, node)
			fingerprints[id] = sha256Hex(NodeMeasurementIdentity(node, DefaultSpeedTestTarget))
		}
	}
	keyParts := make([]any, 0, len(nodes))
	for _, node := range nodes {
		id := asStr(node["id"])
		keyParts = append(keyParts, []any{id, fingerprints[id]})
	}
	key := canonicalJSON(keyParts)

	m.mu.Lock()
	if existing, ok := m.flights[key]; ok {
		m.mu.Unlock()
		<-existing.done
		return existing.result, existing.err
	}
	flight := &nodeTestFlight{done: make(chan struct{})}
	m.flights[key] = flight
	m.mu.Unlock()

	go func() {
		m.run(nodes, fingerprints, flight)
		m.mu.Lock()
		if m.flights[key] == flight {
			delete(m.flights, key)
		}
		m.mu.Unlock()
	}()

	<-flight.done
	return flight.result, flight.err
}

// run：并发 worker 测量；每worker 开始前按最新配置复查指纹（排队期间被编辑 → 作废该点）。
func (m *NodeMeasurements) run(nodes []map[string]any, fingerprints map[string]string, flight *nodeTestFlight) {
	defer close(flight.done)
	m.runMu.Lock()
	defer m.runMu.Unlock()
	outcome := &SpeedTestInvokeResult{
		Results:   map[string]float64{},
		Outcome:   "completed",
		NotInPool: []string{},
		Details:   map[string]*NodeProbeDetail{},
	}
	tested, ok := 0, 0
	var progressMu sync.Mutex
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		ids = append(ids, asStr(node["id"]))
	}
	progress := func(active bool) {
		progressMu.Lock()
		t, o := tested, ok
		progressMu.Unlock()
		if m.events.Progress != nil {
			m.events.Progress(NodeProbeProgress{Tested: t, OK: o, Total: len(nodes), ServerIDs: ids, Active: active})
		}
	}
	progress(true)
	defer progress(false)

	var index int
	var indexMu sync.Mutex
	workers := m.concurrency
	if len(nodes) < workers {
		workers = len(nodes)
	}
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				indexMu.Lock()
				if index >= len(nodes) {
					indexMu.Unlock()
					return
				}
				position := index
				index++
				indexMu.Unlock()

				if m.ctx.Err() != nil {
					progressMu.Lock()
					outcome.Outcome = "interrupted"
					progressMu.Unlock()
					return
				}
				node := nodes[position]
				id := asStr(node["id"])

				// 排队期间被编辑/删除 → 该点作废（runtime/权限/存储失败不是节点不可用证据）。
				saved, err := m.config.Read()
				if err != nil {
					progressMu.Lock()
					outcome.Outcome = "interrupted"
					progressMu.Unlock()
					continue
				}
				current := findServer(saved, id)
				if current == nil || sha256Hex(NodeMeasurementIdentity(current, DefaultSpeedTestTarget)) != fingerprints[id] {
					progressMu.Lock()
					outcome.Outcome = "interrupted"
					progressMu.Unlock()
					continue
				}
				value, err := m.probe.Measure(m.ctx, cloneMap(node), DefaultSpeedTestTarget)
				if err != nil {
					progressMu.Lock()
					outcome.Outcome = "interrupted"
					progressMu.Unlock()
					continue
				}
				if m.ctx.Err() != nil {
					progressMu.Lock()
					outcome.Outcome = "interrupted"
					progressMu.Unlock()
					return
				}
				valueMap, err := observationToMap(value)
				if err != nil || !validNodeObservation(valueMap) {
					progressMu.Lock()
					outcome.Outcome = "interrupted"
					progressMu.Unlock()
					continue
				}
				accepted, err := m.records.Save(id, fingerprints[id], float64(value.TestedAt), valueMap)
				if err != nil || !accepted {
					progressMu.Lock()
					outcome.Outcome = "interrupted"
					progressMu.Unlock()
					continue
				}
				progressMu.Lock()
				outcome.Results[id] = value.Latency
				outcome.Details[id] = value.Detail
				tested++
				if value.Latency >= 0 {
					ok++
				}
				progressMu.Unlock()
				if m.events.Result != nil {
					m.events.Result(id, value)
				}
				progress(true)
			}
		}()
	}
	wg.Wait()
	flight.result = outcome
}

// Close：取消全部在飞测量。
func (m *NodeMeasurements) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cancel()
}
