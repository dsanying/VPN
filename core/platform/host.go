package platform

import (
	"context"
	"time"
)

// Command 是宿主执行原语的最小描述。Shell 非空时按桌面版 exec（shell 字符串）语义执行；
// 否则按 execFile argv 语义执行。二者刻意不可混写，fake-host 可据此钉死注入边界。
type Command struct {
	Shell       string
	File        string
	Args        []string
	Timeout     time.Duration
	WindowsHide bool
}

// ShellCommand 构造 shell 字符串命令（仅用于桌面版本来就使用 shell 的固定命令）。
func ShellCommand(shell string) Command {
	return Command{Shell: shell}
}

// ArgvCommand 构造 argv 命令；用户可控值必须走这里，不经过 shell 拼接。
func ArgvCommand(file string, args ...string) Command {
	return Command{File: file, Args: append([]string(nil), args...)}
}

// WithTimeout 返回带硬超时的同一命令。
func (c Command) WithTimeout(timeout time.Duration) Command {
	c.Timeout = timeout
	return c
}

// NetworkInterfaceAddress 对应 Node os.networkInterfaces() 的地址项。
type NetworkInterfaceAddress struct {
	Address  string
	Family   string // "IPv4" / "IPv6"
	Internal bool
}

// Host 是桌面 OS 执行边界。生产宿主用 networksetup/netsh/resolvectl/注册表等实现；
// 核心包不直接 fork/exec，也不直接读取系统网络状态。
type Host interface {
	Run(ctx context.Context, cmd Command) (stdout string, err error)
	RunSync(cmd Command) (stdout string, err error)
	Sleep(ctx context.Context, delay time.Duration) error
	NetworkInterfaces() map[string][]NetworkInterfaceAddress
	Log(level, message string)
}

func hostLog(host Host, level, message string) {
	if host != nil {
		host.Log(level, message)
	}
}

func hostSleep(ctx context.Context, host Host, delay time.Duration) error {
	if host == nil {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	return host.Sleep(ctx, delay)
}
