package business

import (
	"encoding/json"
	"errors"
	"sync"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- portable-measurement-repository.ts 移植：独立私有数据库文档；每次写重查归属与身份 ----

var digestReRepo = digestRe

// MeasurementRepository：串行化读写；身份失配记录在读路径即清洗（脏则回写）。
type MeasurementRepository struct {
	store      config.DocumentStore
	name       string
	identities func() (map[string]string, error)
	validValue func(value any) bool

	mu sync.Mutex
}

func NewMeasurementRepository(
	store config.DocumentStore,
	name string,
	identities func() (map[string]string, error),
	validValue func(value any) bool,
) *MeasurementRepository {
	return &MeasurementRepository{store: store, name: name, identities: identities, validValue: validValue}
}

// MeasurementRecord：fingerprint + observedAt + value 的持久记录。
type MeasurementRecord struct {
	Fingerprint string
	ObservedAt  float64
	Value       any
}

func validRecordShape(raw any, validValue func(value any) bool) (MeasurementRecord, bool) {
	m, ok := asMap(raw)
	if !ok {
		return MeasurementRecord{}, false
	}
	fingerprint := asStr(m["fingerprint"])
	observedAt, isNum := m["observedAt"].(float64)
	value, hasValue := m["value"]
	if !digestReRepo.MatchString(fingerprint) || !isNum || observedAt < 0 || !hasValue || !validValue(value) {
		return MeasurementRecord{}, false
	}
	return MeasurementRecord{Fingerprint: fingerprint, ObservedAt: observedAt, Value: value}, true
}

func (r *MeasurementRepository) load() (map[string]MeasurementRecord, bool, error) {
	content, found, err := r.store.ReadDocument(r.name)
	if err != nil {
		return nil, false, err
	}
	if !found {
		return map[string]MeasurementRecord{}, false, nil
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(content), &document); err != nil {
		return nil, false, errors.New("Invalid measurement document")
	}
	recordsRaw, ok := asMap(document["records"])
	if asNum(document["schema"]) != 1 || !ok {
		return nil, false, errors.New("Invalid measurement document")
	}
	records := map[string]MeasurementRecord{}
	for id, raw := range recordsRaw {
		if record, valid := validRecordShape(raw, r.validValue); valid {
			records[id] = record
		}
	}
	return records, len(records) != len(recordsRaw), nil
}

func (r *MeasurementRepository) persist(records map[string]MeasurementRecord) error {
	out := map[string]any{}
	for id, record := range records {
		out[id] = map[string]any{
			"fingerprint": record.Fingerprint,
			"observedAt":  record.ObservedAt,
			"value":       record.Value,
		}
	}
	raw, err := json.Marshal(map[string]any{"schema": 1, "records": out})
	if err != nil {
		return err
	}
	return r.store.WriteDocument(r.name, string(raw))
}

// current：load + 身份对账（失配删除，脏标记）。
func (r *MeasurementRepository) current() (map[string]MeasurementRecord, bool, error) {
	records, dirty, err := r.load()
	if err != nil {
		return nil, false, err
	}
	identities, err := r.identities()
	if err != nil {
		return nil, false, err
	}
	for id, record := range records {
		if identities[id] != record.Fingerprint {
			delete(records, id)
			dirty = true
		}
	}
	return records, dirty, nil
}

// Read：读全部有效记录（脏则先回写清洗结果）。
func (r *MeasurementRepository) Read() (map[string]MeasurementRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	records, dirty, err := r.current()
	if err != nil {
		return nil, err
	}
	if dirty {
		if err := r.persist(records); err != nil {
			return nil, err
		}
	}
	out := make(map[string]MeasurementRecord, len(records))
	for id, record := range records {
		out[id] = MeasurementRecord{
			Fingerprint: record.Fingerprint,
			ObservedAt:  record.ObservedAt,
			Value:       deepClone(record.Value),
		}
	}
	return out, nil
}

// Save：校验形状 + 身份匹配 + 时间戳单调才接受；接受或脏则持久化。
func (r *MeasurementRepository) Save(id string, fingerprint string, observedAt float64, value any) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !digestReRepo.MatchString(fingerprint) || observedAt < 0 || !r.validValue(value) {
		return false, errors.New("Invalid measurement observation")
	}
	records, dirty, err := r.load()
	if err != nil {
		return false, err
	}
	identities, err := r.identities()
	if err != nil {
		return false, err
	}
	for key, record := range records {
		if identities[key] != record.Fingerprint {
			delete(records, key)
			dirty = true
		}
	}
	existing, present := records[id]
	accepted := identities[id] == fingerprint && (!present || existing.ObservedAt <= observedAt)
	if accepted {
		records[id] = MeasurementRecord{Fingerprint: fingerprint, ObservedAt: observedAt, Value: deepClone(value)}
	}
	if accepted || dirty {
		if err := r.persist(records); err != nil {
			return false, err
		}
	}
	return accepted, nil
}
