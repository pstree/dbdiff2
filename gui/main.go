package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:frontend/dist
var assets embed.FS

func init() {
	// the event which streams the output of the diff inspector to the frontend.
	application.RegisterEvent[LogLine](eventLog)
}

func main() {
	service := NewConfigService()
	transport := newWebTransport(service.hub)
	service.setWebServer(transport)

	app := application.New(application.Options{
		Name:        "DB Diff",
		Description: "MySQL 数据对比工具",
		Services: []application.Service{
			application.NewService(service),
		},
		// 同一个前端与 IPC 也通过 http 提供，浏览器访问默认关闭，由界面开关启动
		Transport: transport,
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})
	service.SetApp(app)

	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "DB Diff - MySQL 数据对比",
		Width:            1280,
		Height:           860,
		MinWidth:         1000,
		MinHeight:        660,
		BackgroundColour: application.NewRGB(16, 19, 26),
		URL:              "/",
		// 默认以最大化打开，Width/Height 作为还原后的窗口尺寸
		StartState: application.WindowStateMaximised,
	})

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
