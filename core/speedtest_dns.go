package core

// speedtest_dns.go — SpeedTestService 的 DNS-over-TCP 探测 wire 编解码移植：
// buildDnsTcpQuery（A 查询帧）/ parseDnsAResponse（A 记录提取）/ skipDnsName（压缩指针）。
// txid 由调用方注入（TS 用 Math.random；Go 显式参数化，黄金语料以固定 txid 对齐）。

import (
	"encoding/binary"
	"errors"
)

// BuildDNSTCPQuery：hostname 的 A 查询，TCP 两字节长度前缀帧。标签非空过滤（TS filter(Boolean)）、
// 单标签 >63 → invalid-dns-label。label 字节截断语义同 Buffer.from(label,'ascii')（latin1 低字节）。
func BuildDNSTCPQuery(hostname string, qtype uint16, txid uint16) ([]byte, error) {
	var qname []byte
	for _, label := range splitFilterEmpty(hostname, '.') {
		b := asciiBytes(label)
		if len(b) == 0 || len(b) > 63 {
			return nil, errors.New("invalid-dns-label")
		}
		qname = append(qname, byte(len(b)))
		qname = append(qname, b...)
	}
	qname = append(qname, 0)
	body := make([]byte, 12+len(qname)+4)
	binary.BigEndian.PutUint16(body[0:], txid)
	binary.BigEndian.PutUint16(body[2:], 0x0100) // RD
	binary.BigEndian.PutUint16(body[4:], 1)      // QDCOUNT
	// ANCOUNT/NSCOUNT/ARCOUNT 零值（make 零初始化）
	copy(body[12:], qname)
	off := 12 + len(qname)
	binary.BigEndian.PutUint16(body[off:], qtype)
	binary.BigEndian.PutUint16(body[off+2:], 1) // IN
	frame := make([]byte, len(body)+2)
	binary.BigEndian.PutUint16(frame[0:], uint16(len(body)))
	copy(frame[2:], body)
	return frame, nil
}

func splitFilterEmpty(s string, sep byte) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == sep {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	return out
}

// asciiBytes：Node Buffer.from(s,'ascii') 语义——latin1，每码点取低 8 位。
func asciiBytes(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		out = append(out, byte(r&0xff))
	}
	return out
}

// ParseDNSAResponse：提取 A 记录（type=1/class=IN/rdlen=4）；压缩指针仅读跳转不递归。
func ParseDNSAResponse(buf []byte) ([]string, error) {
	if len(buf) < 12 {
		return nil, errors.New("dns-response-short")
	}
	qd := int(binary.BigEndian.Uint16(buf[4:]))
	an := int(binary.BigEndian.Uint16(buf[6:]))
	off := 12
	for range qd {
		next, err := skipDNSName(buf, off)
		if err != nil {
			return nil, err
		}
		off = next + 4 // qtype + qclass
		if off > len(buf) {
			return nil, errors.New("dns-question-truncated")
		}
	}
	ips := []string{}
	for range an {
		next, err := skipDNSName(buf, off)
		if err != nil {
			return nil, err
		}
		off = next
		if off+10 > len(buf) {
			return nil, errors.New("dns-answer-truncated")
		}
		typ := binary.BigEndian.Uint16(buf[off:])
		klass := binary.BigEndian.Uint16(buf[off+2:])
		rdlen := int(binary.BigEndian.Uint16(buf[off+8:]))
		off += 10
		if off+rdlen > len(buf) {
			return nil, errors.New("dns-rdata-truncated")
		}
		if typ == 1 && klass == 1 && rdlen == 4 {
			ips = append(ips, itoaDot(buf[off], buf[off+1], buf[off+2], buf[off+3]))
		}
		off += rdlen
	}
	return ips, nil
}

func itoaDot(a, b, c, d byte) string {
	return itoa(int(a)) + "." + itoa(int(b)) + "." + itoa(int(c)) + "." + itoa(int(d))
}

// skipDNSName：返回 name 后的偏移。指针（0xc0）立即返回 off+2（不跟随），跳转计数语义同 TS
// （jumps>16 → dns-pointer-loop——实际首个指针即返回，循环保护不可达，与 TS 逐字一致保留）。
func skipDNSName(buf []byte, offset int) (int, error) {
	off := offset
	jumps := 0
	for off < len(buf) {
		length := buf[off]
		if length&0xc0 == 0xc0 {
			if off+1 >= len(buf) {
				return 0, errors.New("dns-pointer-truncated")
			}
			jumps++
			if jumps > 16 {
				return 0, errors.New("dns-pointer-loop")
			}
			return off + 2, nil
		}
		if length == 0 {
			return off + 1, nil
		}
		if length&0xc0 != 0 {
			return 0, errors.New("dns-label-invalid")
		}
		off += 1 + int(length)
	}
	return 0, errors.New("dns-name-truncated")
}
