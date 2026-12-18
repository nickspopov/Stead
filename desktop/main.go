// Command stead-desktop is a thin desktop window for one Stead agent home. It talks
// to the running daemon only through internal/localclient over the private
// Unix socket; it never opens agent stores, starts a daemon or owns work.
package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	flags := flag.NewFlagSet("stead-desktop", flag.ContinueOnError)
	home := flags.String("home", "", "initialized agent home; default is the home chosen last time in the window")
	if err := flags.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	app := newApp(*home, filepath.Join(configDir, "Stead Desktop", "home"))
	installNotifications(app.notificationClick, app.notificationFailure)
	err = wails.Run(&options.App{
		Title:       "Stead",
		Width:       1280,
		Height:      820,
		MinWidth:    900,
		MinHeight:   560,
		AssetServer: &assetserver.Options{Assets: assets, Handler: mediaHandler{app}, Middleware: allowModuleScripts},
		OnStartup: func(ctx context.Context) {
			app.startup(ctx)
			watchDrops(ctx)
		},
		OnShutdown: app.shutdown,
		Bind:       []interface{}{app},
		// A file dropped on a WKWebView would navigate the window to it; Wails
		// hands the dropped paths to Go instead (watchDrops).
		DragAndDrop: &options.DragAndDrop{EnableFileDrop: true, DisableWebViewDrop: true},
		Mac:         &mac.Options{Preferences: &mac.Preferences{EnableAutoplayWithoutUserAction: mac.Enabled}, TitleBar: mac.TitleBarHiddenInset(), About: &mac.AboutInfo{Title: "Stead", Message: "Stead agent window. Closing the window does not stop the agent."}},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// allowModuleScripts lets the sandboxed Mermaid iframe (opaque origin) load the
// bundled module scripts: module scripts are always fetched with CORS, and the
// embedded asset server sends no CORS headers of its own.
func allowModuleScripts(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		next.ServeHTTP(w, r)
	})
}
