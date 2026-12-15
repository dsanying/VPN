// PoC: sing-box 作为库内嵌的生死验证（对应重构 P1 的三个核心主张）
//  1. 进程内 Start 同步暴露「空 direct 出站 detour」类错误 —— 配置期拦截，不留到用户真机
//  2. 真实代理数据面：经 mixed 入站穿隧道完成 HTTP 请求，验证嵌入不是空转
//  3. 实例热替换成本毫秒级 —— 取代进程重启编排（ProxyManager 的主要复杂度来源）
package main

import (
	"context"
	"encoding/json"

	commonjson "github.com/sagernet/sing/common/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"time"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
)

func configJSON(dnsDetour string, mixedPort int) []byte {
	dnsServer := map[string]any{
		"type": "https", "tag": "dns-direct", "server": "doh.pub", "server_port": 443, "path": "/dns-query",
		"domain_resolver": "dns-native",
	}
	if dnsDetour != "" {
		dnsServer["detour"] = dnsDetour
	}
	cfg := map[string]any{
		"log": map[string]any{"level": "error", "timestamp": false},
		"dns": map[string]any{
			"servers": []any{map[string]any{"type": "local", "tag": "dns-native"}, dnsServer},
			"final":   "dns-direct",
		},
		"inbounds": []any{
			map[string]any{"type": "mixed", "tag": "mixed-in", "listen": "127.0.0.1", "listen_port": mixedPort},
		},
		"outbounds": []any{map[string]any{"type": "direct", "tag": "direct"}},
		"route": map[string]any{
			"final": "direct", "default_domain_resolver": "dns-native",
		},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		panic(err)
	}
	return data
}

func parseOptions(ctx context.Context, data []byte) option.Options {
	opts, err := commonjson.UnmarshalExtendedContext[option.Options](ctx, data)
	if err != nil {
		panic(err)
	}
	return opts
}

func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func main() {
	ctx := include.Context(context.Background())
	failures := 0
	check := func(name string, ok bool, detail string) {
		status := "PASS"
		if !ok {
			status = "FAIL"
			failures++
		}
		fmt.Printf("[%s] %s %s\n", status, name, detail)
	}

	// ── 验证 1：进程内同步捕获「detour 到空 direct 出站」（本次安卓事故形态）──
	{
		bad := parseOptions(ctx, configJSON("direct", freePort()))
		inst, err := box.New(box.Options{Context: ctx, Options: bad})
		startErr := error(nil)
		if err == nil {
			startErr = inst.Start()
			inst.Close()
		} else {
			startErr = err
		}
		ok := startErr != nil && contains(startErr.Error(), "empty direct outbound")
		check("进程内配置校验拦截空direct-detour", ok, fmt.Sprintf("err=%v", startErr))
	}

	// 正常配置实例
	port := freePort()
	good := parseOptions(ctx, configJSON("", port))
	inst, err := box.New(box.Options{Context: ctx, Options: good})
	if err != nil {
		fmt.Println("[FAIL] box.New:", err)
		os.Exit(1)
	}
	started := time.Now()
	if err := inst.Start(); err != nil {
		fmt.Println("[FAIL] inst.Start:", err)
		os.Exit(1)
	}
	fmt.Printf("[INFO] 实例启动耗时 %v\n", time.Since(started))
	defer inst.Close()

	// ── 验证 2：真实数据面——经 mixed 入站代理拿到目标服务器的响应字节 ──
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "poc-payload-ok")
	}))
	defer target.Close()
	proxyURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	pu, _ := url.Parse(proxyURL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}, Timeout: 5 * time.Second}
	resp, err := client.Get(target.URL)
	bodyOK := false
	if err == nil {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		bodyOK = string(body) == "poc-payload-ok"
	}
	check("真实代理数据面传输", err == nil && bodyOK, fmt.Sprintf("err=%v", err))

	// ── 验证 3：实例热替换成本（进程内新建+启动+关闭旧实例）──
	const rounds = 5
	var worst time.Duration
	for i := 0; i < rounds; i++ {
		port2 := freePort()
		next := parseOptions(ctx, configJSON("", port2))
		t0 := time.Now()
		inst2, err := box.New(box.Options{Context: ctx, Options: next})
		if err != nil {
			panic(err)
		}
		if err := inst2.Start(); err != nil {
			panic(err)
		}
		inst2.Close()
		if d := time.Since(t0); d > worst {
			worst = d
		}
	}
	check("实例热替换毫秒级", worst < 500*time.Millisecond, fmt.Sprintf("%d 次最坏 %v", rounds, worst))

	if failures > 0 {
		fmt.Printf("PoC FAILED: %d 项未过\n", failures)
		os.Exit(1)
	}
	fmt.Println("PoC ALL PASS")
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
