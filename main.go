// Command sbx is the desktop app for sbx. It runs as a normal user and leaves everything privileged to sbxd, which
// it talks to over sbxd's socket.
package main

import (
	"embed"
	"log"
	"os"

	"github.com/tokongs/sbx/internal/api"
	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	socket := os.Getenv("SBX_SOCKET")
	if socket == "" {
		socket = api.DefaultSocket
	}

	client := api.NewClient(socket)

	app := application.New(application.Options{
		Name:        "sbx",
		Description: "Run sandboxes in Firecracker microVMs",
		Services: []application.Service{
			application.NewService(&ImageService{client: client}),
			application.NewService(&SandboxService{client: client}),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:     "sbx",
		Width:     1100,
		Height:    760,
		MinWidth:  720,
		MinHeight: 480,
		URL:       "/",
	})

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
