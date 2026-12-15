package subscription

import (
	"crypto/rand"
	"fmt"
	"time"
)

// 节点身份生成：与 TS 语义一致——id 为 crypto.randomUUID()（v4），时间戳为
// new Date().toISOString()（UTC、毫秒精度、Z 后缀）。每个节点独立生成，
// 同批节点 id 两两不同（122 bit 随机，碰撞概率可忽略——与 TS 同一信任假设）。

func newUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 在所有支持平台不失败；失败等同系统熵源崩溃，panic 比静默弱 id 安全
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}
