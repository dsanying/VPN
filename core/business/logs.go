package business

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- portable-log-repository.ts 移植：有界 durable 客户端日志；写入前脱敏 ----

const maxLogDocumentBytes = 8 * 1024 * 1024

var logLevels = map[string]bool{"debug": true, "info": true, "warn": true, "error": true, "fatal": true}

// LogEntry：日志条目（types.ts LogEntry）。
type LogEntry = map[string]any

// LogRepository：共享日志仓储（UI 与维护宿主共用）。
type LogRepository struct {
	store   config.DocumentStore
	maximum int

	mu       sync.Mutex
	cached   []LogEntry
	hasCache bool
}

func NewLogRepository(store config.DocumentStore, maximum int) (*LogRepository, error) {
	if maximum < 1 || maximum > 10000 {
		return nil, errors.New("Invalid log bound")
	}
	return &LogRepository{store: store, maximum: maximum}, nil
}

func validLogEntryShape(entry LogEntry) bool {
	message, messageOK := entry["message"].(string)
	source, sourceOK := entry["source"].(string)
	level, levelOK := entry["level"].(string)
	timestamp, tsOK := entry["timestamp"].(string)
	if !messageOK || !sourceOK || !levelOK || !tsOK {
		return false
	}
	if !logLevels[level] {
		return false
	}
	_, err := time.Parse(time.RFC3339, timestamp)
	_ = message
	_ = source
	return err == nil
}

func truncateRunesIn(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	// TS slice 按 UTF-16 单元截断——runes 近似（代理对边缘场景）。
	return string(runes[:max])
}

// sanitize：校验 + 脱敏 + 字段白名单裁剪。
func sanitizeLogEntry(entry LogEntry) (LogEntry, error) {
	message, messageOK := entry["message"].(string)
	source, sourceOK := entry["source"].(string)
	level, levelOK := entry["level"].(string)
	timestamp, tsOK := entry["timestamp"].(string)
	if !messageOK || !sourceOK || !levelOK || !tsOK || !logLevels[level] {
		return nil, errors.New("Invalid log entry")
	}
	if _, err := time.Parse(time.RFC3339, timestamp); err != nil {
		return nil, errors.New("Invalid log entry")
	}
	out := LogEntry{
		"timestamp": timestamp,
		"level":     level,
		"message":   truncateRunesIn(RedactLogText(message), 8192),
		"source":    truncateRunesIn(RedactLogText(source), 128),
	}
	if traceID, ok := entry["traceId"].(string); ok {
		if matched := len(traceID) == 32; matched {
			hexOnly := true
			for _, r := range traceID {
				if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
					hexOnly = false
				}
			}
			if hexOnly {
				out["traceId"] = traceID
			}
		}
	}
	if operation, ok := entry["operation"].(string); ok {
		out["operation"] = truncateRunesIn(RedactLogText(operation), 128)
	}
	if phase, ok := entry["phase"].(string); ok {
		switch phase {
		case "start", "progress", "success", "failure":
			out["phase"] = phase
		}
	}
	if duration, ok := entry["durationMs"].(float64); ok && duration >= 0 {
		out["durationMs"] = duration
	}
	if sessionID, ok := entry["sessionId"].(string); ok {
		out["sessionId"] = truncateRunesIn(sessionID, 128)
	}
	if sequence, ok := entry["sequence"].(float64); ok && sequence >= 0 && sequence == float64(int64(sequence)) {
		out["sequence"] = sequence
	}
	if id, ok := entry["id"].(string); ok {
		out["id"] = truncateRunesIn(id, 128)
	}
	if stack, ok := entry["stack"].(string); ok {
		out["stack"] = truncateRunesIn(RedactLogText(stack), 8192)
	}
	return out, nil
}

// bound：尾部 maximum 条 + 从新到旧累计字节帽（最新优先保留）。
func (r *LogRepository) bound(entries []LogEntry) []LogEntry {
	if len(entries) > r.maximum {
		entries = entries[len(entries)-r.maximum:]
	}
	size := 0
	var kept []LogEntry
	for i := len(entries) - 1; i >= 0; i-- {
		raw, err := json.Marshal(entries[i])
		if err != nil {
			continue
		}
		bytes := len(raw) + 1
		if size+bytes > maxLogDocumentBytes {
			break
		}
		size += bytes
		kept = append(kept, entries[i])
	}
	out := make([]LogEntry, 0, len(kept))
	for i := len(kept) - 1; i >= 0; i-- {
		out = append(out, kept[i])
	}
	return out
}

func (r *LogRepository) load() ([]LogEntry, error) {
	if r.hasCache {
		return r.cached, nil
	}
	content, found, err := r.store.ReadDocument("logs")
	if err != nil {
		return nil, err
	}
	if !found {
		r.cached = []LogEntry{}
		r.hasCache = true
		return r.cached, nil
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(content), &saved); err != nil {
		return nil, errors.New("Invalid stored logs")
	}
	entriesRaw, ok := saved["entries"].([]any)
	if asNum(saved["schema"]) != 1 || !ok {
		return nil, errors.New("Invalid stored logs")
	}
	entries := []LogEntry{}
	for _, raw := range entriesRaw {
		m, ok := asMap(raw)
		if !ok || !validLogEntryShape(m) {
			continue
		}
		if sanitized, err := sanitizeLogEntry(m); err == nil {
			entries = append(entries, sanitized)
		}
	}
	r.cached = r.bound(entries)
	r.hasCache = true
	return r.cached, nil
}

// Read：读全部条目（拷贝）。
func (r *LogRepository) Read() ([]LogEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := r.load()
	if err != nil {
		return nil, err
	}
	out := make([]LogEntry, len(entries))
	for i, entry := range entries {
		out[i] = cloneMap(entry)
	}
	return out, nil
}

// Append：追加并持久化；返回本次追加的已脱敏条目。
func (r *LogRepository) Append(entries []LogEntry) ([]LogEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sanitized := make([]LogEntry, 0, len(entries))
	for _, entry := range entries {
		clean, err := sanitizeLogEntry(entry)
		if err != nil {
			return nil, err
		}
		sanitized = append(sanitized, clean)
	}
	existing, err := r.load()
	if err != nil {
		return nil, err
	}
	next := r.bound(append(append([]LogEntry{}, existing...), sanitized...))
	raw, err := json.Marshal(map[string]any{"schema": 1, "entries": next})
	if err != nil {
		return nil, err
	}
	if err := r.store.WriteDocument("logs", string(raw)); err != nil {
		return nil, err
	}
	r.cached = next
	out := make([]LogEntry, len(sanitized))
	for i, entry := range sanitized {
		out[i] = cloneMap(entry)
	}
	return out, nil
}

// Clear：清空日志。
func (r *LogRepository) Clear() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"schema": 1, "entries": []any{}})
	if err := r.store.WriteDocument("logs", string(raw)); err != nil {
		return err
	}
	r.cached = []LogEntry{}
	r.hasCache = true
	return nil
}
