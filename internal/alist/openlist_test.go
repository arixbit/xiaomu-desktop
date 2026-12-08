package alist

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
)

func TestOpenListAuthenticatedBrowseSearchAndPlay(t *testing.T) {
	const token, password = "fixture-token", "fixture-password"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var input map[string]any
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		if r.URL.Path != "/app/api/auth/login" && r.Header.Get("Authorization") != token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/app/api/auth/login":
			if input["username"] != "viewer" || input["password"] != password {
				t.Error("missing login credentials")
			}
			_, _ = fmt.Fprintf(w, `{"code":200,"data":{"token":%q}}`, token)
		case "/app/api/me":
			if r.Method != http.MethodGet {
				t.Errorf("profile method = %q", r.Method)
			}
			_, _ = fmt.Fprint(w, `{"code":200,"data":{"base_path":"/account"}}`)
		case "/app/api/fs/list":
			if input["password"] != "" {
				t.Error("account password reached the list API")
			}
			switch input["path"] {
			case "/":
				_, _ = fmt.Fprint(w, `{"code":200,"data":{"total":1,"content":[{"name":"影片","is_dir":true}]}}`)
			case "/影片":
				_, _ = fmt.Fprint(w, `{"code":200,"data":{"total":1,"content":[{"name":"示例.mp4"}]}}`)
			default:
				t.Errorf("unexpected list path %v", input["path"])
			}
		case "/app/api/fs/search":
			if input["password"] != "" {
				t.Error("account password reached the search API")
			}
			if input["parent"] != "/" || input["keywords"] != "示例" {
				t.Errorf("unexpected search parameters %v, %v", input["parent"], input["keywords"])
			}
			_, _ = fmt.Fprint(w, `{"code":200,"data":{"total":1,"content":[{"name":"示例.mp4","parent":"/account/影片"}]}}`)
		case "/app/api/fs/get":
			if input["password"] != "" {
				t.Error("account password reached the get API")
			}
			if input["path"] != "/影片/示例.mp4" {
				t.Errorf("file path = %v", input["path"])
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = fmt.Fprint(w, `{"code":200,"data":{"name":"示例.mp4","sign":"test+sign"}}`)
		default:
			t.Errorf("unexpected endpoint %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	drive := Drive{Server: server.URL + "/app/", Password: password, Search: true}
	session, err := OpenServer(t.Context(), drive, "viewer")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ReadDirectory(t.Context(), "/", 1)
	if err != nil || len(list.Videos) != 1 {
		t.Fatalf("root browse = %+v, %v", list, err)
	}
	dir, ok := DirectoryPath(list.Videos[0].ID)
	if dir != "/影片" || !ok {
		t.Fatalf("directory path = %q, %v", dir, ok)
	}
	list, err = session.ReadDirectory(t.Context(), dir, 1)
	if err != nil || len(list.Videos) != 1 {
		t.Fatalf("nested browse = %+v, %v", list, err)
	}
	found, err := session.Search(t.Context(), "示例", 1)
	if err != nil || len(found.Videos) != 1 || found.Videos[0].ID != list.Videos[0].ID {
		t.Fatalf("search = %+v, %v; browse = %+v", found, err, list)
	}
	play, err := session.Play(t.Context(), "", catalog.Episode{ID: string(found.Videos[0].ID)})
	wantURL := server.URL + "/app/d/account/%E5%BD%B1%E7%89%87/%E7%A4%BA%E4%BE%8B.mp4?sign=test%2Bsign"
	if err != nil || play.URL != wantURL || len(play.Streams) != 1 || len(play.Streams[0].Headers) != 0 {
		t.Fatalf("fallback playback = %+v, %v", play, err)
	}
}

func TestOpenListLoginDoesNotReplayPasswordAcrossServers(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("OpenList login left its configured server")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/auth/login", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	if _, err := OpenServer(t.Context(), Drive{Server: server.URL, Password: "fixture-password"}, "viewer"); err == nil {
		t.Fatal("login succeeded with a different server")
	}
}

func TestOpenListLoginMasksEchoedPassword(t *testing.T) {
	const password = "fixture-password"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"code":401,"message":%q}`, "Invalid "+password)
	}))
	defer server.Close()
	_, err := OpenServer(t.Context(), Drive{Server: server.URL, Password: password}, "viewer")
	if err == nil || strings.Contains(err.Error(), password) {
		t.Fatal("OpenList login error did not protect the password")
	}
}
