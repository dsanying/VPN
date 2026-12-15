package main

import (
	"context"
	"fmt"
	"os"

	"github.com/dsanying/shadowvpn-core/runtime"
)

// App struct
type App struct {
	ctx context.Context
}

// NewApp creates a new App application struct
func NewApp() *App {
	return &App{}
}

// startup is called when the app starts. The context is saved
// so we can call the runtime methods
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
}

// Greet returns a greeting for the given name
func (a *App) Greet(name string) string {
	return fmt.Sprintf("Hello %s, It's show time!", name)
}

// ValidateConfig 验证 Go 业务内核集成进 wails 后端（同进程调用）。
func (a *App) ValidateConfig(userConfigJSON string) string {
	runtime.Host.StateDirectory = os.TempDir()
	if err := runtime.ValidateConfig([]byte(userConfigJSON)); err != nil {
		return "invalid: " + err.Error()
	}
	return "valid"
}
