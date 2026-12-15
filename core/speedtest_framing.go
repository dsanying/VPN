package core

// speedtest_framing.go — SpeedTestService.measureWarmRtt + warmResponseLength 移植：
// 已建立隧道上两次 GET、只计第二次「响应头收齐」耗时（warm RTT）的报文解析状态机。
// 与 TS 的 latin1 字符串语义等价：Go 直接以字节处理（latin1 恰为字节到码点的一一映射）。
//
// 状态机为传输无关纯逻辑：feedData/feedEnd/feedError 驱动，产出 measured/reason；
// 第二请求的发送时机经 needWrite 暴露给传输层（TS 在 data 回调内直接 conn.write）。

import (
	"bytes"
	"strconv"
	"time"
)

const (
	warmMaxBuffer     = 1024 * 1024
	warmMaxHeaderEnd  = 65536
	warmMaxBodyLength = 1024 * 1024
)

type warmRTTOutcome struct {
	done      bool
	measured  bool
	latencyMs int
	reason    string
}

type warmRTTSession struct {
	target         SpeedTestTarget
	requiredStatus int // 0 = 不要求特定状态码（TS undefined）
	buf            []byte
	firstDone      bool
	finished       bool
	start          time.Time
	now            func() time.Time
	outcome        warmRTTOutcome
	needWrite      bool // 第二请求待发送（TS: conn.write(request) 于首响应消费完）
}

func newWarmRTTSession(target SpeedTestTarget, requiredStatus int, now func() time.Time) *warmRTTSession {
	if now == nil {
		now = time.Now
	}
	return &warmRTTSession{target: target, requiredStatus: requiredStatus, now: now}
}

// requestBytes：origin-form GET（两次请求同文）。
func (s *warmRTTSession) requestBytes() []byte {
	return []byte("GET " + s.target.Path + " HTTP/1.1\r\nHost: " + s.target.HostHeader + "\r\nConnection: keep-alive\r\n\r\n")
}

func (s *warmRTTSession) complete(measured bool, latencyMs int, reason string) {
	if s.finished {
		return
	}
	s.finished = true
	s.outcome = warmRTTOutcome{done: true, measured: measured, latencyMs: latencyMs, reason: reason}
}

func (s *warmRTTSession) feedEnd()   { s.complete(false, 0, "early-close") }
func (s *warmRTTSession) feedError() { s.complete(false, 0, "tunnel-error") }

type framingError struct{ msg string }

func (s *warmRTTSession) feedData(chunk []byte) {
	if s.finished {
		return
	}
	s.buf = append(s.buf, chunk...)
	if len(s.buf) > warmMaxBuffer {
		s.complete(false, 0, "http-response-too-large")
		return
	}
	defer func() {
		if r := recover(); r != nil {
			if fe, ok := r.(framingError); ok {
				_ = fe
				s.complete(false, 0, "http-framing-invalid")
				return
			}
			panic(r)
		}
	}()
	for {
		end := bytes.Index(s.buf, []byte("\r\n\r\n"))
		if end < 0 {
			if len(s.buf) > warmMaxHeaderEnd {
				s.complete(false, 0, "http-header-too-large")
			}
			return
		}
		if end > warmMaxHeaderEnd {
			s.complete(false, 0, "http-header-too-large")
			return
		}
		header := string(s.buf[:end])
		code := ParseHTTPStatusCode(header)
		if code == nil {
			s.complete(false, 0, "http-unparsable")
			return
		}
		if *code >= 100 && *code < 200 && *code != 101 {
			s.buf = s.buf[end+4:]
			continue
		}
		if !s.firstDone {
			length, incomplete := warmResponseLength(s.buf, header, end+4, *code)
			if incomplete {
				return
			}
			s.buf = s.buf[length:]
			if len(s.buf) > 0 {
				s.complete(false, 0, "http-framing-invalid")
				return
			}
			s.firstDone = true
			s.start = s.now()
			s.needWrite = true
			return
		}
		if !IsAcceptableSpeedTestStatus(*code) ||
			(s.requiredStatus != 0 && *code != s.requiredStatus) {
			s.complete(false, 0, "http-"+strconv.Itoa(*code))
		} else {
			elapsed := s.now().Sub(s.start)
			ms := int(elapsed/time.Millisecond) + boolToInt(elapsed%time.Millisecond >= time.Millisecond/2)
			s.complete(true, ms, "")
		}
		return
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// takeNeedWrite：传输层取走「该发第二请求」信号（一次性）。
func (s *warmRTTSession) takeNeedWrite() bool {
	w := s.needWrite
	s.needWrite = false
	return w
}

// warmResponseLength：消费第一次响应体的边界计算。返回总消费长度；
// incomplete=true 表示数据未到齐（TS undefined 语义）；framing 违例 panic framingError（TS throw）。
func warmResponseLength(buf []byte, header string, bodyStart, code int) (int, bool) {
	if code == 204 || code == 304 {
		return bodyStart, false
	}
	lengths := matchHeaderValues(header, "content-length")
	encodingsRaw := matchHeaderValues(header, "transfer-encoding")
	encodings := make([]string, len(encodingsRaw))
	for i, e := range encodingsRaw {
		encodings[i] = lowerASCII(e)
	}
	if len(encodings) > 0 {
		if len(lengths) > 0 || len(encodings) != 1 || encodings[0] != "chunked" {
			panic(framingError{"ambiguous-framing"})
		}
		offset := bodyStart
		for {
			lineEnd := bytes.Index(buf[offset:], []byte("\r\n"))
			if lineEnd < 0 {
				return 0, true
			}
			lineEnd += offset
			line := string(buf[offset:lineEnd])
			if !validChunkSizeLine(line) {
				panic(framingError{"invalid-chunk"})
			}
			sizeStr := line
			if semi := indexByteStr(line, ';'); semi >= 0 {
				sizeStr = line[:semi]
			}
			size := parseHexJS(sizeStr)
			if size < 0 || size > warmMaxBodyLength {
				panic(framingError{"invalid-size"})
			}
			offset = lineEnd + 2
			if size == 0 {
				if len(buf) >= offset+2 && string(buf[offset:offset+2]) == "\r\n" {
					return offset + 2, false
				}
				trailersEnd := bytes.Index(buf[offset:], []byte("\r\n\r\n"))
				if trailersEnd < 0 {
					return 0, true
				}
				return offset + trailersEnd + 4, false
			}
			if len(buf) < offset+size+2 {
				return 0, true
			}
			if string(buf[offset+size:offset+size+2]) != "\r\n" {
				panic(framingError{"invalid-chunk-end"})
			}
			offset += size + 2
		}
	}
	// Close-delimited 响应无法在暖身请求上复用。
	allDigits := len(lengths) > 0
	differing := false
	for _, v := range lengths {
		if !isAllDigits(v) {
			allDigits = false
			break
		}
		if v != lengths[0] {
			differing = true
		}
	}
	if len(lengths) == 0 || !allDigits || differing {
		panic(framingError{"missing-length"})
	}
	length := parseDecimalJS(lengths[0])
	if length < 0 || length > warmMaxBodyLength {
		panic(framingError{"invalid-length"})
	}
	if len(buf) >= bodyStart+length {
		return bodyStart + length, false
	}
	return 0, true
}

// matchHeaderValues：/^name:\s*(.*?)\s*$/gim 在 header 块上的逐行匹配。
// JS \s 含 \xa0；行间 \r 由尾部 \s* 吸收。值修剪两侧 JS 空白（惰性匹配 + 尾部 \s*$ 的净效果）。
func matchHeaderValues(header, name string) []string {
	var out []string
	pos := 0
	for pos <= len(header) {
		lineEnd := len(header)
		if idx := indexByteStr(header[pos:], '\n'); idx >= 0 {
			lineEnd = pos + idx
		}
		line := header[pos:lineEnd]
		if len(line) >= len(name) && stringsEqualFoldASCII(line[:len(name)], name) &&
			len(line) > len(name) && line[len(name)] == ':' {
			v := line[len(name)+1:]
			v = trimJSWhitespaceLeft(v)
			v = trimJSWhitespaceRight(v)
			out = append(out, v)
		}
		if lineEnd == len(header) {
			break
		}
		pos = lineEnd + 1
	}
	return out
}

func stringsEqualFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 32
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 32
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 32
		}
	}
	return string(b)
}

func trimJSWhitespaceLeft(s string) string {
	i := 0
	for i < len(s) && isJSWhitespace(s[i]) {
		i++
	}
	return s[i:]
}

func trimJSWhitespaceRight(s string) string {
	i := len(s)
	for i > 0 && isJSWhitespace(s[i-1]) {
		i--
	}
	return s[:i]
}

func indexByteStr(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// validChunkSizeLine：/^[0-9a-f]+(?:;[^\r\n]*)?$/i
func validChunkSizeLine(line string) bool {
	i := 0
	for i < len(line) {
		c := line[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			i++
		} else {
			break
		}
	}
	if i == 0 {
		return false
	}
	if i == len(line) {
		return true
	}
	if line[i] != ';' {
		return false
	}
	// 扩展部分 [^\r\n]* —— line 按 \r\n 切出，本就不含 \r\n，恒真
	return true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseHexJS：Number.parseInt(s, 16) 已验格式（纯 hex digit）→ 精确整数；
// 超 Number.isSafeInteger（2^53）→ -1（TS 语义：!isSafeInteger → throw）。
func parseHexJS(s string) int {
	n := int64(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		var d int64
		switch {
		case c >= '0' && c <= '9':
			d = int64(c - '0')
		case c >= 'a' && c <= 'f':
			d = int64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = int64(c-'A') + 10
		default:
			return -1
		}
		n = n*16 + d
		if n > 1<<53 {
			return -1
		}
	}
	return int(n)
}

func parseDecimalJS(s string) int {
	n := int64(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int64(c-'0')
		if n > 1<<53 {
			return -1
		}
	}
	return int(n)
}
