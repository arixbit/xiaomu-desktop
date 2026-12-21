package main

import (
	"context"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/arixbit/xiaomu-desktop/internal/tmdb"
)

func TestPosterSMBLookupCancelsOnRemoveAndClose(t *testing.T) {
	for _, action := range []string{"remove", "close"} {
		t.Run(action, func(t *testing.T) {
			a := &app{dispatch: func(func()) {}}
			a.smb.servers = []savedSMB{{ID: "share", Address: "nas.example.com", Share: "Fixture"}}
			started := make(chan struct{})
			release := make(chan struct{})
			stopped := make(chan error, 1)
			defer close(release)
			a.localPoster.newSearcher = func(string) localPosterSearcher {
				return posterSearchFunc(func(ctx context.Context, _, _ string, _ tmdb.Kind) ([]tmdb.Match, error) {
					close(started)
					select {
					case <-ctx.Done():
						stopped <- ctx.Err()
						return nil, ctx.Err()
					case <-release:
						return nil, nil
					}
				})
			}
			a.queueSMBPosters("share", []smb.Work{{Title: "Fixture"}})
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("SMB poster search did not start")
			}
			if action == "remove" {
				a.removeSMB("share")
				t.Cleanup(a.close)
			} else {
				a.close()
			}
			select {
			case err := <-stopped:
				if err != context.Canceled {
					t.Fatalf("poster request returned %v, want canceled", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("poster request kept running after %s", action)
			}
		})
	}
}

func TestPosterSMBDispatchedResultsRespectRemoval(t *testing.T) {
	a := &app{}
	a.smb.servers = []savedSMB{
		{ID: "retained", Address: "nas.example.com", Share: "Retained"},
		{ID: "removed", Address: "nas.example.com", Share: "Removed"},
	}
	t.Cleanup(a.close)
	updates := make(chan func(), 2)
	contexts := make(chan context.Context, 2)
	a.dispatch = func(fn func()) { updates <- fn }
	const poster = "https://example.com/poster.jpg"
	a.localPoster.newSearcher = func(string) localPosterSearcher {
		return posterSearchFunc(func(ctx context.Context, title, _ string, _ tmdb.Kind) ([]tmdb.Match, error) {
			contexts <- ctx
			return []tmdb.Match{{ID: 1, Title: title, PosterURL: poster}}, nil
		})
	}
	for _, id := range []string{"retained", "removed"} {
		a.queueSMBPosters(id, []smb.Work{{Key: "work", Title: "Fixture"}})
		var apply func()
		select {
		case apply = <-updates:
		case <-time.After(5 * time.Second):
			t.Fatal("poster search did not queue a result")
		}
		ctx := <-contexts
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("poster search did not return after queueing result")
		}
		if id == "removed" {
			a.removeSMB(id)
		}
		apply()
		want := poster
		if id == "removed" {
			want = ""
		}
		if got := a.smbPoster(id, "work"); got != want {
			t.Fatalf("poster after %s = %q, want %q", id, got, want)
		}
	}
}
