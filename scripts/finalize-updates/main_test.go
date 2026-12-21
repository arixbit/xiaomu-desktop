package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFinalizeUpdates(t *testing.T) {
	out := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	want := map[string]string{}
	add := func(target, name, data string) string {
		t.Helper()
		dir := filepath.Join(out, target)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
		files = append(files, path)
		want[path] = data
		return path
	}
	add("darwin-universal", "update-darwin-universal.json", "frozen bridge fixture")
	for _, platform := range []string{"darwin", "windows", "linux"} {
		for _, arch := range []string{"arm64", "amd64"} {
			target := platform + "-" + arch
			name := "xiaomu-0.11.6-" + target + ".tar.gz"
			add(target, name, target)
			sum := sha256.Sum256([]byte(target))
			signature := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sum[:]))
			const old = "https://github.com/arixbit/xiaomu-desktop/releases/download/"
			manifest := fmt.Sprintf(`{"version":"0.11.6","notes":"fixture","url":"%sv0.11.6/%s","size":%d,"signature":"%s"}`, old, name, len(target), signature)
			path := add(target, "update-"+target+".json", manifest)
			want[path] = strings.Replace(manifest, old, "https://dl.arixbit.me/desktop/", 1)
		}
	}
	// A later platform build must preserve already finalized manifests.
	for range 2 {
		if err := finalize(out, "0.11.6", pub, files); err != nil {
			t.Fatal(err)
		}
		sums, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
		if err != nil || bytes.Count(sums, []byte("\n")) != len(files) {
			t.Fatalf("checksums %s: %v", sums, err)
		}
		for path, expected := range want {
			got, err := os.ReadFile(path)
			if err != nil || string(got) != expected {
				t.Fatalf("%s = %q, %v", path, got, err)
			}
			if !strings.Contains(string(sums), fmt.Sprintf("%x  %s\n", sha256.Sum256(got), filepath.Base(path))) {
				t.Fatalf("missing final checksum for %s", path)
			}
		}
	}
	if err := os.WriteFile(files[1], bytes.Repeat([]byte("x"), len(want[files[1]])), 0644); err != nil {
		t.Fatal(err)
	}
	if err := finalize(out, "0.11.6", pub, files); err == nil {
		t.Fatal("accepted modified archive")
	}
}
