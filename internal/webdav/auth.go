package webdav

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
)

type authTransport struct {
	base               http.RoundTripper
	origin             url.URL
	username, password string
	accepted           *atomic.Pointer[acceptedAuth]
}

type acceptedAuth struct {
	digest map[string]string // nil when Basic was negotiated
	cnonce string
	count  atomic.Uint32
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.username == "" && t.password == "" || !sameOrigin(req.URL, &t.origin) {
		return t.base.RoundTrip(req)
	}
	root := strings.TrimRight(t.origin.Path, "/")
	inScope := req.URL.Path == root || strings.HasPrefix(req.URL.Path, root+"/")
	first := req
	var cached *acceptedAuth
	if inScope {
		cached = t.accepted.Load()
		if cached != nil {
			if signed := t.authorize(req, cached); signed != nil {
				first = signed
			}
		}
	}
	resp, err := t.base.RoundTrip(first)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	if cached != nil {
		t.accepted.CompareAndSwap(cached, nil)
	}
	retry, accepted := t.challenge(req, resp.Header.Values("WWW-Authenticate"))
	if retry == nil {
		return resp, nil
	}
	_ = resp.Body.Close()
	if req.GetBody != nil {
		retry.Body, err = req.GetBody()
		if err != nil {
			return nil, err
		}
	}
	resp, err = t.base.RoundTrip(retry)
	if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 400 && inScope {
		t.accepted.CompareAndSwap(nil, accepted)
	}
	return resp, err
}

func (t *authTransport) challenge(req *http.Request, headers []string) (*http.Request, *acceptedAuth) {
	challenges, basic := authChallenges(headers)
	for _, digest := range challenges {
		var random [16]byte
		_, _ = rand.Read(random[:])
		accepted := &acceptedAuth{digest: digest, cnonce: hex.EncodeToString(random[:])}
		if signed := t.authorize(req, accepted); signed != nil {
			return signed, accepted
		}
	}
	if basic {
		accepted := &acceptedAuth{}
		return t.authorize(req, accepted), accepted
	}
	return nil, nil
}

func (t *authTransport) authorize(req *http.Request, accepted *acceptedAuth) *http.Request {
	if accepted.digest == nil {
		signed := req.Clone(req.Context())
		signed.SetBasicAuth(t.username, t.password)
		return signed
	}
	nc := fmt.Sprintf("%08x", accepted.count.Add(1))
	header := digestAuthorization(req, accepted.digest, t.username, t.password, accepted.cnonce, nc)
	if header == "" {
		return nil
	}
	signed := req.Clone(req.Context())
	signed.Header.Set("Authorization", header)
	return signed
}

func authChallenges(headers []string) (digest []map[string]string, basic bool) {
	for _, header := range headers {
		var current map[string]string
		for _, field := range authFields(header) {
			field = strings.TrimSpace(field)
			end := strings.IndexAny(field, " \t=")
			if end < 0 {
				end = len(field)
			}
			token, rest := field[:end], strings.TrimSpace(field[end:])
			if !strings.HasPrefix(rest, "=") {
				current = nil
				switch strings.ToLower(token) {
				case "basic":
					basic = true
				case "digest":
					current = make(map[string]string)
					digest = append(digest, current)
				}
				field = rest
			}
			if key, value, ok := strings.Cut(field, "="); ok && current != nil {
				current[strings.ToLower(strings.TrimSpace(key))] = unquoteAuth(strings.TrimSpace(value))
			}
		}
	}
	return digest, basic
}

// Commas separate both parameters and challenges, but can also appear in
// quoted values such as qop="auth,auth-int".
func authFields(header string) []string {
	var fields []string
	start := 0
	quoted, escaped := false, false
	for i := range len(header) {
		if escaped {
			escaped = false
			continue
		}
		switch header[i] {
		case '\\':
			escaped = quoted
		case '"':
			quoted = !quoted
		case ',':
			if !quoted {
				fields = append(fields, header[start:i])
				start = i + 1
			}
		}
	}
	return append(fields, header[start:])
}

func unquoteAuth(value string) string {
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return value
	}
	value = value[1 : len(value)-1]
	var result strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] == '\\' && i+1 < len(value) {
			i++
		}
		result.WriteByte(value[i])
	}
	return result.String()
}

var escapeAuth = strings.NewReplacer("\\", "\\\\", "\"", "\\\"")

func quoteAuth(value string) string {
	return "\"" + escapeAuth.Replace(value) + "\""
}

func digestAuthorization(req *http.Request, challenge map[string]string, username, password, cnonce, nc string) string {
	realm, ok := challenge["realm"]
	nonce := challenge["nonce"]
	if !ok || nonce == "" {
		return ""
	}
	algorithm := strings.ToUpper(challenge["algorithm"])
	if algorithm == "" {
		algorithm = "MD5"
	}
	session := strings.HasSuffix(algorithm, "-SESS")
	algorithm = strings.TrimSuffix(algorithm, "-SESS")
	var newHash func() hash.Hash
	switch algorithm {
	case "MD5":
		newHash = md5.New
	case "SHA-256":
		newHash = sha256.New
	case "SHA-512-256":
		newHash = sha512.New512_256
	default:
		return ""
	}
	if session {
		algorithm += "-sess"
	}
	h := func(value string) string {
		digest := newHash()
		_, _ = io.WriteString(digest, value)
		return hex.EncodeToString(digest.Sum(nil))
	}
	qop := ""
	for option := range strings.SplitSeq(challenge["qop"], ",") {
		switch strings.TrimSpace(option) {
		case "auth":
			qop = "auth"
		case "auth-int":
			if qop == "" {
				qop = "auth-int"
			}
		}
	}
	if qop == "" && challenge["qop"] != "" {
		return ""
	}
	uri := req.URL.RequestURI()
	ha1 := h(username + ":" + realm + ":" + password)
	if session {
		ha1 = h(ha1 + ":" + nonce + ":" + cnonce)
	}
	a2 := req.Method + ":" + uri
	if qop == "auth-int" {
		var content []byte
		if req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				return ""
			}
			content, err = io.ReadAll(body)
			_ = body.Close()
			if err != nil {
				return ""
			}
		}
		a2 += ":" + h(string(content))
	}
	response := h(ha1 + ":" + nonce + ":" + h(a2))
	if qop != "" {
		response = h(ha1 + ":" + nonce + ":" + nc + ":" + cnonce + ":" + qop + ":" + h(a2))
	}
	if challenge["userhash"] == "true" {
		username = h(username + ":" + realm)
	}
	fields := []string{
		"username=" + quoteAuth(username), "realm=" + quoteAuth(realm), "nonce=" + quoteAuth(nonce),
		"uri=" + quoteAuth(uri), "algorithm=" + algorithm, "response=" + quoteAuth(response),
	}
	if opaque, ok := challenge["opaque"]; ok {
		fields = append(fields, "opaque="+quoteAuth(opaque))
	}
	if qop != "" || session {
		fields = append(fields, "cnonce="+quoteAuth(cnonce))
	}
	if qop != "" {
		fields = append(fields, "qop="+qop, "nc="+nc)
	}
	if challenge["userhash"] == "true" {
		fields = append(fields, "userhash=true")
	}
	return "Digest " + strings.Join(fields, ", ")
}
