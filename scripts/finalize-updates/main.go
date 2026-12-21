// finalize-updates runs after MyGo builds, before any release files are uploaded.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arixbit/xiaomu-desktop/internal/updatefeed"
)

func main() {
	if len(os.Args) < 5 {
		log.Fatal("usage: finalize-updates OUT VERSION PUBLIC_KEY FILE...")
	}
	pub, err := base64.StdEncoding.DecodeString(os.Args[3])
	if err != nil || len(pub) != ed25519.PublicKeySize {
		log.Fatal("invalid update public key")
	}
	if err := finalize(os.Args[1], os.Args[2], pub, os.Args[4:]); err != nil {
		log.Fatal(err)
	}
}

func digest(path string) ([32]byte, int64, error) {
	var sum [32]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	copy(sum[:], h.Sum(nil))
	return sum, n, err
}

func finalize(out, version string, pub ed25519.PublicKey, files []string) error {
	for _, path := range files {
		name := filepath.Base(path)
		if strings.HasPrefix(name, "update-") && name != "update-darwin-universal.json" {
			target := filepath.Base(filepath.Dir(path))
			if name != "update-"+target+".json" {
				return fmt.Errorf("unexpected manifest: %s", path)
			}
			if err := finalizeManifest(path, version, target, pub); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
	}
	sums := make(map[string][32]byte)
	for _, path := range files {
		name := filepath.Base(path)
		sum, n, err := digest(path)
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("empty file: %s", path)
		}
		if previous, ok := sums[name]; ok && previous != sum {
			return fmt.Errorf("conflicting release files: %s", name)
		}
		sums[name] = sum
	}
	var lines strings.Builder
	for _, name := range slices.Sorted(maps.Keys(sums)) {
		fmt.Fprintf(&lines, "%x  %s\n", sums[name], name)
	}
	return os.WriteFile(filepath.Join(out, "SHA256SUMS"), []byte(lines.String()), 0644)
}

func finalizeManifest(path, version, target string, pub ed25519.PublicKey) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m struct {
		Version   string `json:"version"`
		URL       string `json:"url"`
		Signature string `json:"signature"`
		Size      int64  `json:"size"`
	}
	if len(data) > 1<<20 {
		return fmt.Errorf("manifest exceeds 1 MiB")
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	dl, github := updatefeed.Archives(version, target)
	if dl == "" || m.Version != version || (m.URL != github && m.URL != dl) || m.Size <= 0 || m.Size > 1<<30 {
		return fmt.Errorf("unexpected update version, URL or size")
	}
	sum, n, err := digest(filepath.Join(filepath.Dir(path), filepath.Base(dl)))
	if err != nil {
		return err
	}
	sig, err := base64.StdEncoding.DecodeString(m.Signature)
	if n != m.Size || err != nil || !ed25519.Verify(pub, sum[:], sig) {
		return fmt.Errorf("archive size or signature mismatch")
	}
	if m.URL == dl {
		return nil
	}
	// MyGo signs the archive digest, not the URL. Preserve all other bytes.
	oldURL, _ := json.Marshal(github)
	newURL, _ := json.Marshal(dl)
	if bytes.Count(data, oldURL) != 1 {
		return fmt.Errorf("ambiguous archive URL")
	}
	return os.WriteFile(path, bytes.Replace(data, oldURL, newURL, 1), 0644)
}
