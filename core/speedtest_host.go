package core

// speedtest_host.go — TempCoreHost 的生产实现（os/exec sing-box 子进程），逐语义对应 TS：
// findFreePorts（同时绑定再释放）/ checkProbeConfig（`sing-box check`，exit code 区分配置拒绝 vs
// 校验不可用）/ spawn + stdout/stderr 64K 环形收集 / waitForPortReady（TCP 轮询——仅就绪信号，
// 不作代理可用证据）/ stopProbeProcess（SIGTERM → 2s SIGKILL，不让出 single-flight 槽给残留会话）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ExecTempCoreHost：sing-box 二进制路径 + 配置写入目录注入。
type ExecTempCoreHost struct {
	BinaryPath string
	WorkDir    string
}

func (h *ExecTempCoreHost) FindFreePorts(count int) ([]int, error) {
	listeners := make([]net.Listener, 0, count)
	ports := make([]int, 0, count)
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	for range count {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, l)
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

func (h *ExecTempCoreHost) configPath() (string, error) {
	if err := os.MkdirAll(h.WorkDir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(h.WorkDir, "speedtest_*.json")
	if err != nil {
		return "", err
	}
	name := f.Name()
	_ = f.Close()
	return name, nil
}

// CheckProbeConfig：`sing-box check -c`——exit code 非零且非超时 kill → 配置拒绝（false, nil）；
// 其余异常（二进制缺失/超时）→ err（TS 'Probe core validation unavailable' 中断语义）。
func (h *ExecTempCoreHost) CheckProbeConfig(config map[string]any) (bool, error) {
	file, err := h.configPath()
	if err != nil {
		return false, err
	}
	defer os.Remove(file)
	data, err := json.Marshal(config)
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.BinaryPath, "check", "-c", file)
	cmd.WaitDelay = time.Second
	var output bytes.Buffer
	output.Grow(65536)
	cmd.Stdout = &ringWriter{limit: 65536}
	cmd.Stderr = &ringWriter{limit: 65536}
	err = cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && ctx.Err() == nil {
		return false, nil // 配置被 check 拒绝——隔离语义的正常分支
	}
	return false, errors.New("Probe core validation unavailable")
}

func (h *ExecTempCoreHost) StartProbe(config map[string]any) (ProbeProcess, error) {
	file, err := h.configPath()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(config)
	if err != nil {
		os.Remove(file)
		return nil, err
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		os.Remove(file)
		return nil, err
	}
	cmd := exec.Command(h.BinaryPath, "run", "-c", file)
	p := &execProbeProcess{cmd: cmd, configFile: file, waited: make(chan struct{})}
	cmd.Stdout = &p.stdout
	cmd.Stderr = &p.stderr
	if err := cmd.Start(); err != nil {
		os.Remove(file)
		return nil, err
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.waited)
	}()
	return p, nil
}

// WaitPortReady：TCP 轮询（500ms 连超时 + 200ms 间隔）。仅就绪信号——sing-box 已监听 ≠ 代理可用。
func (h *ExecTempCoreHost) WaitPortReady(port int, timeout time.Duration) bool {
	start := time.Now()
	for time.Since(start) < timeout {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), 500*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

type execProbeProcess struct {
	cmd        *exec.Cmd
	configFile string
	stdout     ringWriter
	stderr     ringWriter
	waited     chan struct{}
	err        error
}

func (p *execProbeProcess) Exited() bool {
	if p.waited == nil {
		return false
	}
	select {
	case <-p.waited:
		return true
	default:
		return false
	}
}

func (p *execProbeProcess) Output() string {
	stderr := p.stderr.String()
	stdout := p.stdout.String()
	return strings.TrimSpace(strings.Join(filterNonEmpty([]string{stderr, stdout}), "\n"))
}

func filterNonEmpty(in []string) []string {
	out := in[:0]
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Stop：SIGTERM → 2s 未退 SIGKILL（stopProbeProcess 语义）。
func (p *execProbeProcess) Stop() error {
	if p.waited == nil {
		return nil
	}
	select {
	case <-p.waited:
		os.Remove(p.configFile)
		return nil
	default:
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-p.waited:
	case <-time.After(2 * time.Second):
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-p.waited
	}
	os.Remove(p.configFile)
	return nil
}

// ringWriter：尾部 limit 字节环形（TS slice(-65536) 语义）。
type ringWriter struct {
	buf   bytes.Buffer
	limit int
	mu    sync.Mutex
}

func (w *ringWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	limit := w.limit
	if limit <= 0 {
		limit = 65536
	}
	if len(p) >= limit {
		w.buf.Reset()
		w.buf.Write(p[len(p)-limit:])
		return len(p), nil
	}
	w.buf.Write(p)
	if w.buf.Len() > limit {
		excess := w.buf.Len() - limit
		w.buf.Next(excess)
	}
	return len(p), nil
}

func (w *ringWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}
