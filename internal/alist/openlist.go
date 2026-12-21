package alist

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/httpx"
	"golang.org/x/net/http/httpguts"
)

// NormalizeServer validates a directly entered OpenList address. A URL path
// is the HTTP deployment prefix, while a Drive's StartPath is a file path.
func NormalizeServer(address string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("请输入 http 或 https 的 OpenList 服务器地址")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// OpenServer creates a session from a single drive entered in the desktop UI.
// Drives without usernames use the server's guest access.
func OpenServer(ctx context.Context, drive Drive, username string) (*Session, error) {
	address, err := NormalizeServer(drive.Server)
	if err != nil {
		return nil, err
	}
	host, _ := url.Parse(address)
	drive.Server = address
	drive.StartPath = "/"
	if drive.Name == "" {
		drive.Name = host.Host
	}
	client := httpx.NewClient(12 * time.Second)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		// Login and filesystem requests may both contain a password.
		if len(via) >= 10 || req.URL.Scheme != host.Scheme || req.URL.Host != host.Host || req.URL.User != nil {
			return http.ErrUseLastResponse
		}
		return nil
	}
	s := &Session{drives: []Drive{drive}, client: client, direct: true}
	if username == "" {
		return s, nil
	}
	var login struct {
		Token string `json:"token"`
	}
	if err := s.apiPost(ctx, address, "/api/auth/login", map[string]string{
		"username": username,
		"password": drive.Password,
	}, &login); err != nil {
		return nil, fmt.Errorf("登录 OpenList 失败：%w", err)
	}
	if login.Token == "" {
		return nil, fmt.Errorf("OpenList 没有返回登录令牌")
	}
	s.token = login.Token
	// The filesystem API's password is for a protected path. Once signed
	// in, the account password has no place in filesystem requests.
	s.drives[0].Password = ""
	var user struct {
		BasePath string `json:"base_path"`
	}
	if err := s.apiRequest(ctx, http.MethodGet, address, "/api/me", nil, &user); err != nil {
		return nil, fmt.Errorf("读取 OpenList 账号目录失败：%w", err)
	}
	s.basePath = path.Clean("/" + user.BasePath)
	return s, nil
}

func openListLinkHeaders(values ...json.RawMessage) map[string]string {
	var headers map[string]string
	for _, value := range values {
		// OpenList's documented "header" string is Markdown shown above the
		// listing. Some compatible servers return a map with link headers.
		var fields map[string]json.RawMessage
		if json.Unmarshal(value, &fields) != nil {
			continue
		}
		for name, raw := range fields {
			name = http.CanonicalHeaderKey(name)
			if name != "Referer" && name != "User-Agent" {
				continue
			}
			var header string
			if json.Unmarshal(raw, &header) != nil {
				var entries []string
				if json.Unmarshal(raw, &entries) != nil || len(entries) != 1 {
					continue
				}
				header = entries[0]
			}
			header = strings.TrimSpace(header)
			if header == "" || !httpguts.ValidHeaderFieldValue(header) {
				continue
			}
			if name == "Referer" {
				u, err := url.Parse(header)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
					continue
				}
			}
			if headers == nil {
				headers = make(map[string]string)
			}
			headers[name] = header
		}
	}
	return headers
}

// ReadDirectory browses a direct OpenList session at a path inside the user's root.
func (s *Session) ReadDirectory(ctx context.Context, directory string, page int) (catalog.Page, error) {
	if !s.direct {
		return catalog.Page{}, fmt.Errorf("目录浏览需要直接连接 OpenList 服务器")
	}
	return s.directoryPage(ctx, 0, path.Clean("/"+directory), max(1, page))
}

// DirectoryPath extracts the directory to browse from an OpenList item ID.
func DirectoryPath(id catalog.ID) (string, bool) {
	idx, directory, filePath, ok := decodeItemID(string(id))
	return filePath, ok && idx == 0 && directory
}
