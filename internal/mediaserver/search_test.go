package mediaserver

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSearchItems(t *testing.T) {
	for _, product := range []Product{ProductEmby, ProductJellyfin} {
		t.Run(string(product), func(t *testing.T) {
			const user = "fixture-user"
			const token = "fixture-token"
			const term = "星空 & 海"
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				q := r.URL.Query()
				if r.Method != http.MethodGet || q.Get("SearchTerm") != term || q.Get("Recursive") != "true" ||
					q.Get("IncludeItemTypes") != "Movie,Series,Video" || q.Get("Limit") != "2" ||
					q.Get("EnableTotalRecordCount") != "true" {
					t.Error("search request has incorrect Items query")
				}
				if strings.Contains(r.URL.RawQuery, token) {
					t.Error("session token appeared in the search URL")
				}
				switch product {
				case ProductEmby:
					if r.URL.Path != "/media/Users/"+user+"/Items" || q.Has("UserId") {
						t.Error("Emby search did not use the user-specific Items route")
					}
					auth := r.Header.Get("X-Emby-Authorization")
					if !strings.HasPrefix(auth, "Emby ") || !strings.Contains(auth, `UserId="`+user+`"`) ||
						r.Header.Get("X-Emby-Token") != token {
						t.Error("Emby search did not carry the selected account session")
					}
				case ProductJellyfin:
					if r.URL.Path != "/media/Items" || q.Get("UserId") != user {
						t.Error("Jellyfin search did not use the Items route with UserId")
					}
					auth := r.Header.Get("Authorization")
					if !strings.HasPrefix(auth, "MediaBrowser ") || !strings.Contains(auth, `Token="`+token+`"`) ||
						r.Header.Get("X-Emby-Token") != "" {
						t.Error("Jellyfin search did not carry the selected account session")
					}
				}
				w.Header().Set("Content-Type", "application/json")
				switch q.Get("ParentId") {
				case "":
					if q.Has("ParentId") {
						t.Error("all-library search sent a parent filter")
					}
					switch q.Get("StartIndex") {
					case "0":
						io.WriteString(w, `{"Items":[{"Id":"fixture-movie","Type":"Movie","Name":"星空 & 海","ImageTags":{"Primary":"fixture-tag"}},{"Id":"fixture-person","Type":"Person"}],"TotalRecordCount":3}`)
					case "2":
						io.WriteString(w, `{"items":[{"id":"fixture-series","type":"Series","name":"星空 & 海"}],"totalRecordCount":3}`)
					default:
						t.Error("unexpected search page offset")
						http.Error(w, "incorrect offset", http.StatusBadRequest)
					}
				case "fixture-library":
					if q.Get("StartIndex") != "0" {
						t.Error("scoped search should start at offset zero")
					}
					io.WriteString(w, `{"items":[{"id":"fixture-scoped-movie","type":"Movie","name":"星空 & 海"}],"totalRecordCount":1}`)
				default:
					t.Error("unexpected search parent filter")
					http.Error(w, "incorrect parent filter", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			session := Session{BaseURL: server.URL + "/media", Product: product, UserID: user, AccessToken: token, DeviceID: "fixture-device"}

			first, err := Search(t.Context(), session, "", "  "+term+"  ", 0, 2)
			if err != nil || first.Total != 3 || first.Next != 2 || len(first.Items) != 1 {
				t.Fatalf("first page = %+v, err = %v", first, err)
			}
			if movie := first.Items[0]; movie.ID != "fixture-movie" || !movie.Playable || movie.ImageURL == "" {
				t.Fatalf("movie = %+v", movie)
			}
			next, err := Search(t.Context(), session, "", term, first.Next, 2)
			if err != nil || next.Next != 0 || len(next.Items) != 1 || next.Items[0].ID != "fixture-series" || !next.Items[0].Folder {
				t.Fatalf("last page = %+v, err = %v", next, err)
			}
			scoped, err := Search(t.Context(), session, "fixture-library", term, 0, 2)
			if err != nil || scoped.Next != 0 || len(scoped.Items) != 1 || scoped.Items[0].ID != "fixture-scoped-movie" {
				t.Fatalf("scoped page = %+v, err = %v", scoped, err)
			}
			if empty, err := Search(t.Context(), session, "", "  ", 0, 2); err != nil || len(empty.Items) != 0 || requests.Load() != 3 {
				t.Fatalf("blank search = %+v, err = %v, requests = %d", empty, err, requests.Load())
			}
		})
	}
}

func TestSearchRedirectKeepsQueryOnServer(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Items" {
			http.Redirect(w, r, "/search?"+r.URL.RawQuery, http.StatusFound)
			return
		}
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer origin.Close()

	session := Session{BaseURL: origin.URL, Product: ProductJellyfin, UserID: "fixture-user", AccessToken: "fixture-token"}
	_, err := Search(t.Context(), session, "", "测试片名", 0, 0)
	if hits.Load() != 0 {
		t.Fatal("search request reached a different server")
	}
	if err == nil {
		t.Fatal("search redirect should fail")
	}
}

func TestSearchPreservesAuthAndCancellationErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	session := Session{BaseURL: server.URL, Product: ProductEmby, UserID: "fixture-user", AccessToken: "fixture-token"}
	if _, err := Search(t.Context(), session, "", "测试片名", 0, 0); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("search error = %v, want %v", err, ErrUnauthorized)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Search(ctx, session, "", "测试片名", 0, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled search error = %v, want %v", err, context.Canceled)
	}
}
