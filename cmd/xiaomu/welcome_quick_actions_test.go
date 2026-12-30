package main

import (
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestWelcomeQuickActionsFitAndOpen(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	for _, size := range []struct {
		name          string
		width, height int
	}{
		{"default", 1120, 760},
		{"minimum", 640, 420},
	} {
		t.Run(size.name, func(t *testing.T) {
			fixture := filepath.Join(t.TempDir(), "welcome.mp4")
			var opened string
			a := &app{
				pickLocalFile: func() ([]string, error) {
					return []string{fixture}, nil
				},
				openLocal: func(path string) (*ui.VideoPlayer, error) {
					opened = path
					return ui.NewVideoPlayer(&stillVideo{})
				},
			}
			t.Cleanup(a.close)
			tt := ui.NewTester(a.view, size.width, size.height)
			if _, ok := tt.Find("配置地址"); ok {
				t.Fatal("configuration input should only appear after opening the import dialog")
			}

			labels := [...]string{"打开本地视频", "导入片源", "连接 Emby / Jellyfin", "打开视频链接"}
			var rows [len(labels)]ui.Rect
			for i, label := range labels {
				row, ok := tt.Find(label)
				if !ok {
					t.Fatalf("%s missing from the empty home: %v", label, tt.Texts())
				}
				if row.W < 260 || row.H < 44 || row.X < 0 || row.Y < 0 || row.X+row.W > float32(size.width) || row.Y+row.H > float32(size.height) {
					t.Fatalf("%s must be a full-width row in the viewport: %+v", label, row)
				}
				if i > 0 && row.Y < rows[i-1].Y+rows[i-1].H {
					t.Fatalf("%s overlaps or precedes %s: %+v, %+v", label, labels[i-1], row, rows[i-1])
				}
				rows[i] = row
			}
			clickTrailingEdge := func(row ui.Rect) { tt.ClickAt(row.X+row.W-8, row.Y+row.H/2) }

			clickTrailingEdge(rows[3])
			if !a.linkOpen || !tt.Focused("地址") {
				t.Fatal("clicking the right edge of the link row must open the link dialog and focus its address")
			}
			tt.Key(0, ui.KeyEscape)
			if a.linkOpen {
				t.Fatal("Escape should close the link dialog")
			}

			clickTrailingEdge(rows[2])
			if !a.media.addOpen || a.browser.importOpen || a.route() != routeHome || !tt.Focused("服务器地址") {
				t.Fatal("the media server row must open the server form directly from home and focus the address")
			}
			tt.Key(0, ui.KeyEscape)
			if a.media.addOpen || a.route() != routeHome || !tt.Focused("连接 Emby / Jellyfin") {
				t.Fatal("Escape should close the server form, stay on home and restore focus to its row")
			}

			clickTrailingEdge(rows[1])
			if !a.browser.importOpen || !tt.Focused("配置地址") {
				t.Fatal("clicking the right edge of the source row must open the import dialog and focus its address")
			}
			tt.Key(0, ui.KeyEscape)
			if a.browser.importOpen {
				t.Fatal("Escape should close the import dialog")
			}

			clickTrailingEdge(rows[0])
			if opened != fixture || !a.playingFile || a.library.root != nil {
				t.Fatalf("local row must open the chosen file without importing any source: opened=%q playingFile=%v", opened, a.playingFile)
			}
		})
	}
}

func TestWelcomeQuickActionsKeyboard(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	a := &app{}
	t.Cleanup(a.close)
	tt := ui.NewTester(a.view, 640, 420)
	for range 30 {
		tt.Key(0, ui.KeyTab)
		if tt.Focused("打开视频链接") {
			tt.Key(0, ui.KeyEnter)
			if !a.linkOpen || !tt.Focused("地址") {
				t.Fatal("Enter on the focused link row should open the link dialog and focus the address")
			}
			tt.Key(0, ui.KeyEscape)
			if a.linkOpen || !tt.Focused("打开视频链接") {
				t.Fatal("Escape should close the link dialog and restore focus to its row")
			}
			return
		}
	}
	t.Fatal("Tab could not reach the link row")
}

func TestWelcomeQuickActionsFileDrop(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	fixture := filepath.Join(t.TempDir(), "welcome.mp4")
	var opened string
	openCount := 0
	a := &app{openLocal: func(path string) (*ui.VideoPlayer, error) {
		opened = path
		openCount++
		return ui.NewVideoPlayer(&stillVideo{})
	}}
	t.Cleanup(a.close)
	tt := ui.NewTester(a.view, 640, 420)
	const hint = "松开以打开本地视频"

	if tt.DragFiles(12, 100) || tt.HasText(hint) {
		t.Fatal("drag over the sidebar must not show the welcome drop hint")
	}
	row, ok := tt.Find("打开本地视频")
	if !ok {
		t.Fatal("missing local video row")
	}
	x, y := row.X+row.W/2, row.Y+row.H/2
	if !tt.DragFiles(x, y) || !tt.HasText(hint) {
		t.Fatal("drag over the welcome body must show its drop hint")
	}
	tt.DragFilesOut()
	if tt.HasText(hint) {
		t.Fatal("leaving the window must clear the drop hint")
	}
	if !tt.DropFiles(x, y, fixture) || opened != fixture || !a.playingFile {
		t.Fatalf("welcome drop did not open the video: opened=%q playingFile=%v", opened, a.playingFile)
	}
	tt.Frame()
	if openCount != 1 || tt.HasText(hint) {
		t.Fatalf("drop must open the video once and clear the hint: opens=%d hint=%v", openCount, tt.HasText(hint))
	}
}
