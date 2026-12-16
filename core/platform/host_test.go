package platform

import (
	"context"
	"os"
	"sync"
	"time"
)

type fakeHost struct {
	mu           sync.Mutex
	commands     []Command
	syncCommands []Command
	run          func(cmd Command) (string, error)
	runSync      func(cmd Command) (string, error)
	interfaces   map[string][]NetworkInterfaceAddress
	logs         []string
}

func (h *fakeHost) Run(ctx context.Context, cmd Command) (string, error) {
	h.mu.Lock()
	h.commands = append(h.commands, cmd)
	h.mu.Unlock()
	if h.run != nil {
		return h.run(cmd)
	}
	return "", nil
}

func (h *fakeHost) RunSync(cmd Command) (string, error) {
	h.mu.Lock()
	h.syncCommands = append(h.syncCommands, cmd)
	h.mu.Unlock()
	if h.runSync != nil {
		return h.runSync(cmd)
	}
	if h.run != nil {
		return h.run(cmd)
	}
	return "", nil
}

func (h *fakeHost) Sleep(ctx context.Context, delay time.Duration) error { return nil }

func (h *fakeHost) NetworkInterfaces() map[string][]NetworkInterfaceAddress { return h.interfaces }

func (h *fakeHost) Log(level, message string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, level+":"+message)
}

func (h *fakeHost) allCommands() []Command {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := append([]Command(nil), h.commands...)
	return append(out, h.syncCommands...)
}

type memoryProxyMarkers struct {
	mu     sync.Mutex
	marker *SystemProxyMarker
}

func (s *memoryProxyMarkers) Load() (*SystemProxyMarker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.marker == nil {
		return nil, os.ErrNotExist
	}
	copy := *s.marker
	return &copy, nil
}

func (s *memoryProxyMarkers) Save(marker *SystemProxyMarker) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := *marker
	s.marker = &copy
	return nil
}

func (s *memoryProxyMarkers) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marker = nil
	return nil
}

type memoryDNSMarkers struct {
	mu     sync.Mutex
	marker *SystemDNSMarker
}

func (s *memoryDNSMarkers) Load() (*SystemDNSMarker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.marker == nil {
		return nil, os.ErrNotExist
	}
	copy := *s.marker
	copy.Original = copyStringSlicesMap(s.marker.Original)
	copy.OriginalOrder = append([]string(nil), s.marker.OriginalOrder...)
	return &copy, nil
}

func (s *memoryDNSMarkers) Save(marker *SystemDNSMarker) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := *marker
	copy.Original = copyStringSlicesMap(marker.Original)
	copy.OriginalOrder = append([]string(nil), marker.OriginalOrder...)
	s.marker = &copy
	return nil
}

func (s *memoryDNSMarkers) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marker = nil
	return nil
}

func commandText(cmd Command) string {
	if cmd.Shell != "" {
		return "sh:" + cmd.Shell
	}
	out := "argv:" + cmd.File
	for _, arg := range cmd.Args {
		out += " " + arg
	}
	return out
}

func commandsText(commands []Command) []string {
	out := []string{}
	for _, cmd := range commands {
		out = append(out, commandText(cmd))
	}
	return out
}
