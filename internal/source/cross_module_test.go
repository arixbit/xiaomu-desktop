package source

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/arixbit/xiaomu-desktop/internal/config"
)

func TestOpenCrossModuleDefault(t *testing.T) {
	const reexport = `export {default} from "./impl.js";`
	const imported = `import Demo from "./impl.js"; export default Demo;`
	const drpy = `import * as dep from "assets://js/lib/catvod.js";
export default {init() {}, home() {return JSON.stringify({class: [{type_id: dep.label, type_name: dep.label}]});}};`
	const spider = `export default class Demo extends Spider {
  homeContent() {return {class: [{type_id: "fongmi", type_name: "Demo"}]};}
}`
	for _, tc := range []struct {
		name, file, entry, impl string
		kind                    config.Kind
		deps                    int32
	}{
		{"drpy re-export", "drpy2.js", reexport, drpy, config.KindDRPY2, 1},
		{"drpy imported binding", "drpy2.js", imported, drpy, config.KindDRPY2, 1},
		{"FongMi imported binding", "entry.js", imported, `import {Spider} from "catvod";` + spider, config.KindFongMi, 0},
		{"FongMi re-export", "entry.js", reexport, `import {Spider} from "catvod";` + spider, config.KindFongMi, 0},
		{"FongMi asset binding", "entry.js", imported, `import {Spider} from "assets://js/lib/catvod.js";` + spider, config.KindFongMi, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var entries, impls, deps, entryRuns, implRuns atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/javascript")
				switch r.URL.Path {
				case "/" + tc.file:
					entries.Add(1)
					fmt.Fprintf(w, "req(%q);\n%s", "http://"+r.Host+"/entry-run", tc.entry)
				case "/impl.js":
					impls.Add(1)
					fmt.Fprintf(w, "req(%q);\n%s", "http://"+r.Host+"/impl-run", tc.impl)
				case "/catvod.js":
					deps.Add(1)
					fmt.Fprint(w, `export const label = "drpy2";`)
				case "/entry-run":
					entryRuns.Add(1)
				case "/impl-run":
					implRuns.Add(1)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			api := srv.URL + "/" + tc.file
			site := config.Site{Type: 3, API: api, Kind: config.Classify(3, api, "", "")}
			s, categories, err := Open(context.Background(), site, "")
			if err == nil {
				defer s.Close()
			}
			t.Logf("kind=%s requests(entry,impl,dep)=%d,%d,%d runs=%d,%d", site.Kind, entries.Load(), impls.Load(), deps.Load(), entryRuns.Load(), implRuns.Load())
			if site.Kind != tc.kind || err != nil || len(categories) != 1 || string(categories[0].ID) != string(tc.kind) {
				t.Fatalf("categories=%+v err=%v, want %s", categories, err, tc.kind)
			}
			if entries.Load() != 1 || impls.Load() != 1 || deps.Load() != tc.deps || entryRuns.Load() != 1 || implRuns.Load() != 1 {
				t.Fatal("unexpected module fetch or evaluation count")
			}
		})
	}
}
