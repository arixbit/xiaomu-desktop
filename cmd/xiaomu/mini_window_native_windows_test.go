package main

import (
	"fmt"
	"os"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func TestMain(m *testing.M) {
	if os.Getenv("XIAOMU_NATIVE_WINDOW_TEST") != "1" {
		os.Exit(m.Run())
	}
	result := make(chan int, 1)
	mygo.App.OnWindowAllClosed(func() {}) // Keep the event loop running between cases.
	mygo.App.WhenReady(func() {
		go func() {
			result <- m.Run()
			mygo.App.Quit()
		}()
	})
	if err := mygo.App.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(<-result)
}

func TestNativeWindowsMiniWindow(t *testing.T) {
	if os.Getenv("XIAOMU_NATIVE_WINDOW_TEST") != "1" {
		t.Skip("set XIAOMU_NATIVE_WINDOW_TEST=1 on an interactive Windows desktop")
	}
	for _, tc := range []struct {
		name                  string
		maximized, fullscreen bool
	}{
		{name: "normal"},
		{name: "normal_fullscreen", fullscreen: true},
		{name: "maximized", maximized: true},
		{name: "maximized_fullscreen", maximized: true, fullscreen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mygo.RunOnMain(func() {
				win := mygo.NewWindow(mygo.WindowOptions{
					Title:         "小幕迷你小窗测试",
					Width:         800,
					Height:        540,
					MinWidth:      defaultMinWinW,
					MinHeight:     defaultMinWinH,
					TitleBarStyle: mygo.TitleBarHiddenInset,
					Vibrancy:      mygo.VibrancyGlass,
					Content:       ui.View(func(c *ui.Context) { ui.Text(c, "测试画面") }),
				})
				defer win.Close()
				win.Show()
				a := &app{window: win}
				normal := win.Bounds()
				if tc.maximized {
					win.Maximize()
					if !win.IsMaximized() {
						t.Error("failed to maximize the native window")
						return
					}
				}
				before := win.Bounds()
				if tc.fullscreen {
					a.togglePlayerFullScreen()
					if !win.IsFullScreen() {
						t.Error("failed to enter native full screen")
						return
					}
				}

				a.enterMiniMode()
				if !a.playerExtra.miniMode || win.IsMaximized() || win.IsFullScreen() || !win.IsAlwaysOnTop() {
					t.Errorf("enter mini: mini=%v maximized=%v fullscreen=%v topmost=%v", a.playerExtra.miniMode, win.IsMaximized(), win.IsFullScreen(), win.IsAlwaysOnTop())
				}
				outer, client := win.Bounds(), win.ContentBounds()
				if !windowsMiniNear(outer.Width, miniWindowWidth, 2) || !windowsMiniNear(outer.Height, miniWindowHeight, 2) {
					t.Errorf("mini outer bounds = %+v, want %d×%d DIPs", outer, miniWindowWidth, miniWindowHeight)
				}
				// Allow for the native resize frame and DPI rounding.
				if !windowsMiniRectNear(client, outer, 24) {
					t.Errorf("mini client bounds = %+v, want close to outer bounds %+v", client, outer)
				}

				a.exitMiniMode()
				if a.playerExtra.miniMode || win.IsMaximized() != tc.maximized || win.IsFullScreen() || win.IsAlwaysOnTop() {
					t.Errorf("exit mini: mini=%v maximized=%v fullscreen=%v topmost=%v", a.playerExtra.miniMode, win.IsMaximized(), win.IsFullScreen(), win.IsAlwaysOnTop())
				}
				if got := win.Bounds(); !windowsMiniRectNear(got, before, 2) {
					t.Errorf("bounds after exit = %+v, want %+v", got, before)
				}
				if tc.maximized {
					win.Unmaximize()
					if got := win.Bounds(); !windowsMiniRectNear(got, normal, 2) {
						t.Errorf("normal bounds after unmaximize = %+v, want %+v", got, normal)
					}
				}
			})
		})
	}
}

func windowsMiniNear(got, want, tolerance int) bool {
	return got >= want-tolerance && got <= want+tolerance
}

func windowsMiniRectNear(got, want mygo.Rectangle, tolerance int) bool {
	return windowsMiniNear(got.X, want.X, tolerance) &&
		windowsMiniNear(got.Y, want.Y, tolerance) &&
		windowsMiniNear(got.Width, want.Width, tolerance) &&
		windowsMiniNear(got.Height, want.Height, tolerance)
}
