package business

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- portable-subscription-measurements.ts 移植：连通性测量（HTTP 可达性，非节点可用性） ----

// LinkProbe：单路由探测结果。
type LinkProbe struct {
	Status     string  `json:"status"` // reachable | http-error | timeout | failed | unavailable
	HTTPStatus int     `json:"httpStatus,omitempty"`
	LatencyMs  float64 `json:"latencyMs,omitempty"`
}

// SubscriptionConnectivity：双路由连通性快照。
type SubscriptionConnectivity struct {
	Direct    LinkProbe `json:"direct"`
	Current   LinkProbe `json:"current"`
	CheckedAt string    `json:"checkedAt"`
}

// ProbeProgress：过程进度（绝不写成完成的缓存观测）。
type ProbeProgress struct {
	SubscriptionID string     `json:"subscriptionId"`
	URL            string     `json:"url"`
	StartedAt      float64    `json:"startedAt,omitempty"`
	Route          string     `json:"route,omitempty"`
	Probe          *LinkProbe `json:"probe,omitempty"`
}

func validProbeShape(probe map[string]any) bool {
	switch asStr(probe["status"]) {
	case "reachable", "http-error", "timeout", "failed", "unavailable":
	default:
		return false
	}
	if raw, present := probe["httpStatus"]; present {
		status, isNum := raw.(float64)
		if !isNum || status != float64(int64(status)) || status < 100 || status > 599 {
			return false
		}
	}
	if raw, present := probe["latencyMs"]; present {
		latency, isNum := raw.(float64)
		if !isNum || latency < 0 {
			return false
		}
	}
	return true
}

// isSubscriptionConnectivity：持久化观测形状校验。
func isSubscriptionConnectivity(value any) bool {
	data, ok := asMap(value)
	if !ok {
		return false
	}
	checkedAt := asStr(data["checkedAt"])
	if checkedAt == "" {
		return false
	}
	if _, err := time.Parse("2006-01-02T15:04:05.000Z07:00", checkedAt); err != nil {
		if _, err2 := time.Parse(time.RFC3339, checkedAt); err2 != nil {
			return false
		}
	}
	direct, ok1 := asMap(data["direct"])
	current, ok2 := asMap(data["current"])
	return ok1 && ok2 && validProbeShape(direct) && validProbeShape(current)
}

type linkCheckFlight struct {
	cancel context.CancelFunc
	done   chan struct{}
	result *SubscriptionConnectivity
	err    error
}

// SubscriptionMeasurements：页面读已存结果；配置变化与显式刷新才调 Check。
type SubscriptionMeasurements struct {
	config   *config.ConfigRepository
	host     HostTextTransport
	publish  func(records map[string]*SubscriptionConnectivity)
	records  *MeasurementRepository
	progress func(value ProbeProgress)

	mu      sync.Mutex
	flights map[string]*linkCheckFlight
	closed  bool
}

func NewSubscriptionMeasurements(
	repository *config.ConfigRepository,
	store config.DocumentStore,
	host HostTextTransport,
	publish func(records map[string]*SubscriptionConnectivity),
	progress func(value ProbeProgress),
) *SubscriptionMeasurements {
	m := &SubscriptionMeasurements{
		config:   repository,
		host:     host,
		publish:  publish,
		progress: progress,
		flights:  map[string]*linkCheckFlight{},
	}
	m.records = NewMeasurementRepository(store, "subscription-measurements", func() (map[string]string, error) {
		saved, err := repository.Read()
		if err != nil {
			return nil, err
		}
		out := map[string]string{}
		for _, sub := range subscriptionList(saved) {
			out[asStr(sub["id"])] = sha256Hex(SubscriptionMeasurementIdentity(sub))
		}
		return out, nil
	}, isSubscriptionConnectivity)
	return m
}

func connectivityToMap(value *SubscriptionConnectivity) map[string]any {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func mapToConnectivity(value any) *SubscriptionConnectivity {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var out SubscriptionConnectivity
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return &out
}

// Read：读全部持久化连通性观测。
func (m *SubscriptionMeasurements) Read() (map[string]*SubscriptionConnectivity, error) {
	records, err := m.records.Read()
	if err != nil {
		return nil, err
	}
	out := map[string]*SubscriptionConnectivity{}
	for id, record := range records {
		if value := mapToConnectivity(record.Value); value != nil {
			out[id] = value
		}
	}
	return out, nil
}

// Check：测量一个订阅的双路由连通性。同 id+指纹去重共享飞行。
func (m *SubscriptionMeasurements) Check(id string) (*SubscriptionConnectivity, error) {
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
	sub := findSubscription(saved, id)
	if sub == nil {
		return nil, errors.New("Subscription not found")
	}
	fingerprint := sha256Hex(SubscriptionMeasurementIdentity(sub))
	key := canonicalJSON([]any{id, fingerprint})

	m.mu.Lock()
	if existing, ok := m.flights[key]; ok {
		m.mu.Unlock()
		<-existing.done
		return existing.result, existing.err
	}
	ctx, cancel := context.WithCancel(context.Background())
	flight := &linkCheckFlight{cancel: cancel, done: make(chan struct{})}
	m.flights[key] = flight
	m.mu.Unlock()

	go func() {
		m.runCheck(ctx, flight, id, asStr(sub["url"]), fingerprint)
		m.mu.Lock()
		if m.flights[key] == flight {
			delete(m.flights, key)
		}
		m.mu.Unlock()
	}()

	<-flight.done
	return flight.result, flight.err
}

func (m *SubscriptionMeasurements) runCheck(ctx context.Context, flight *linkCheckFlight, id, rawURL, fingerprint string) {
	defer close(flight.done)
	observedAt := time.Now()
	emit := func(value ProbeProgress) {
		if m.progress != nil {
			m.progress(value)
		}
	}
	emit(ProbeProgress{SubscriptionID: id, URL: rawURL, StartedAt: float64(observedAt.UnixMilli())})

	requester := NewHostTextRequester(m.host)
	probe := func(route string) LinkProbe {
		start := time.Now()
		response, err := requester.Request(ctx, rawURL, route, DefaultSubscriptionUserAgent, true)
		if err != nil {
			// 取消向上抛——由调用方判 ctx。
			if ctx.Err() != nil {
				return LinkProbe{Status: "failed"}
			}
			status := "failed"
			switch HostErrorCode(err) {
			case "HTTP_ROUTE_UNAVAILABLE":
				status = "unavailable"
			case "HTTP_TIMEOUT":
				status = "timeout"
			}
			return LinkProbe{Status: status}
		}
		result := LinkProbe{
			HTTPStatus: response.Status,
			LatencyMs:  float64(time.Since(start).Milliseconds()),
		}
		if response.Status >= 200 && response.Status < 300 {
			result.Status = "reachable"
		} else {
			result.Status = "http-error"
		}
		return result
	}

	// 独立双路由并行（各自有界原生超时，非确认轮询）。
	type routed struct {
		route string
		probe LinkProbe
	}
	results := make(chan routed, 2)
	for _, route := range []string{"direct", "current"} {
		go func(route string) {
			value := probe(route)
			if ctx.Err() == nil {
				emit(ProbeProgress{SubscriptionID: id, URL: rawURL, Route: route, Probe: &value})
			}
			results <- routed{route, value}
		}(route)
	}
	var direct, current LinkProbe
	for range 2 {
		r := <-results
		if r.route == "direct" {
			direct = r.probe
		} else {
			current = r.probe
		}
	}
	if ctx.Err() != nil {
		flight.err = ErrAborted
		return
	}
	value := &SubscriptionConnectivity{
		Direct:    direct,
		Current:   current,
		CheckedAt: isoTime(observedAt),
	}
	valueMap := connectivityToMap(value)
	if valueMap == nil {
		flight.err = errors.New("Invalid native measurement")
		return
	}
	if _, err := m.records.Save(id, fingerprint, float64(observedAt.UnixMilli()), valueMap); err != nil {
		flight.err = err
		return
	}
	if m.publish != nil {
		if records, err := m.Read(); err == nil && m.publish != nil {
			m.publish(records)
		}
	}
	flight.result = value
}

// Cancel：取消该订阅的在飞探测。
func (m *SubscriptionMeasurements) Cancel(id string) {
	m.mu.Lock()
	var targets []*linkCheckFlight
	for key, flight := range m.flights {
		var parsed []any
		if err := json.Unmarshal([]byte(key), &parsed); err == nil && len(parsed) > 0 && parsed[0] == id {
			targets = append(targets, flight)
		}
	}
	m.mu.Unlock()
	for _, flight := range targets {
		flight.cancel()
	}
}

// Close：取消全部在飞探测。
func (m *SubscriptionMeasurements) Close() {
	m.mu.Lock()
	flights := m.flights
	m.flights = map[string]*linkCheckFlight{}
	m.closed = true
	m.mu.Unlock()
	for _, flight := range flights {
		flight.cancel()
	}
}
