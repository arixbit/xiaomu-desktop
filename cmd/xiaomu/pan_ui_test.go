package main

import (
	"testing"

	"github.com/arixbit/xiaomu-desktop/internal/pan"
	"github.com/egoist/mygo/ui"
)

func TestPanShareLoadingView(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	// Hold the loading state without sending a request to the provider.
	a := &app{closed: true}
	a.openPanShare(pan.ShareRef{Provider: pan.ProviderBaidu, ShareID: "sample", RawURL: "https://example.com/s/sample"})
	a.closed = false
	a.jobs[jobTitle].cancel = func() {}
	tt := ui.NewTester(a.view, 960, 640)
	if !tt.HasText("读取中…") {
		t.Fatalf("missing loading indicator: %q", tt.Texts())
	}
}
