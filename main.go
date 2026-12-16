// HFSync downloads Hugging Face models to this computer and keeps copies on another disk.
package main

import (
	"embed"
	"io/fs"
	"log"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:frontend/dist
var assets embed.FS

func init() {
	application.RegisterEvent[[]Job]("jobs")
	application.RegisterEvent[string]("changed")
}

func main() {
	dist, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		log.Fatal(err)
	}
	svc, err := NewService()
	if err != nil {
		log.Fatal(err)
	}
	app := application.New(application.Options{
		Name:        "HFSync",
		Description: "Download, back up and manage Hugging Face models",
		Services:    []application.Service{application.NewService(svc)},
		Assets:      application.AssetOptions{Handler: application.AssetFileServerFS(dist), DisableLogging: true},
		Mac:         application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
		ShouldQuit:  svc.confirmQuit,
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "com.denis.hfsync",
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				if w := application.Get().Window.Current(); w != nil {
					w.Focus()
				}
			},
		},
	})
	applyTheme(svc.cfg.Theme) // before there is a window, so that it doesn't flash
	if runtime.GOOS == "darwin" {
		menu := app.NewMenu()
		menu.AddRole(application.AppMenu)
		menu.AddRole(application.EditMenu)
		menu.AddRole(application.WindowMenu)
		app.Menu.Set(menu)
	}
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "HFSync", Width: 1120, Height: 740, MinWidth: 940, MinHeight: 520, URL: "/",
		Mac: application.MacWindow{
			// The window is dragged by --wails-draggable areas (see style.css).
			// InvisibleTitleBarHeight would also drag from inputs under it.
			TitleBar: application.MacTitleBarHiddenInset,
			Backdrop: application.MacBackdropNormal,
		},
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
