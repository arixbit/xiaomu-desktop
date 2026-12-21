package source

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/arixbit/xiaomu-desktop/internal/config"
)

func TestOpenMisclassifiedDrpyObject(t *testing.T) {
	engine, err := os.ReadFile("../drpy/testdata/engine.js")
	if err != nil {
		t.Fatal(err)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/entry.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write(engine)
		case "/rule.js":
			fmt.Fprintf(w, "var rule = {host:%q, class_name:\"电影\", class_url:\"1\", url:\"/list/fyclass/fypage\"};", srv.URL)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s, categories, err := Open(context.Background(), config.Site{Kind: config.KindFongMi, Type: 3, API: srv.URL + "/entry.js", Ext: srv.URL + "/rule.js"}, "../drpy/assets")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(categories) != 1 || categories[0].ID != "1" {
		t.Fatalf("categories: %+v", categories)
	}
}

func TestHomeRecommendationsWithoutCategorySelection(t *testing.T) {
	for _, kind := range []config.Kind{config.KindJSON, config.KindXML, config.KindDRPY2, config.KindFongMi, config.KindXBPQ} {
		t.Run(string(kind), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch kind {
				case config.KindJSON:
					if r.URL.Query().Get("t") != "" {
						t.Error("home unnecessarily selected a category")
					}
					fmt.Fprint(w, `{"list":[{"vod_id":"home","vod_name":"首页影片"}],"pagecount":1}`)
				case config.KindXML:
					fmt.Fprint(w, `<rss><list><video><id>home</id><name>首页影片</name></video></list></rss>`)
				case config.KindDRPY2:
					w.Header().Set("Content-Type", "text/javascript")
					fmt.Fprint(w, `export default {init(){}, home(){return JSON.stringify({class:[]})}, homeVod(){return JSON.stringify({list:[{vod_id:'home',vod_name:'首页影片'}]})}};`)
				case config.KindFongMi:
					w.Header().Set("Content-Type", "text/javascript")
					fmt.Fprint(w, `import {Spider} from 'catvod'; export default class Demo extends Spider { homeVideoContent(){return {list:[{vod_id:'home',vod_name:'首页影片'}]}} }`)
				case config.KindXBPQ:
					fmt.Fprint(w, `<a href="/film" title="首页影片"><img src="/poster.jpg"></a>`)
				}
			}))
			defer srv.Close()
			ext, err := json.Marshal(map[string]string{"主页url": srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			s, categories, err := Open(context.Background(), config.Site{Kind: kind, API: srv.URL + "/entry.js", Ext: string(ext)}, "")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			page, _, err := Home(context.Background(), s, categories)
			if err != nil || len(page.Videos) != 1 || page.Videos[0].Name != "首页影片" {
				t.Fatalf("home=%+v err=%v", page, err)
			}
		})
	}
}

func TestHomeKeepsVideosReturnedWithCategories(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, `export default {init(){},home(){return JSON.stringify({class:[],list:[{vod_id:'home',vod_name:'首页影片'}]})},homeVod(){throw new Error('must use returned home list')}};`)
	}))
	defer srv.Close()
	s, categories, err := Open(context.Background(), config.Site{Kind: config.KindDRPY2, API: srv.URL + "/home.js"}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	page, _, err := Home(context.Background(), s, categories)
	if err != nil || len(page.Videos) != 1 || page.Videos[0].ID != "home" {
		t.Fatalf("home=%+v err=%v", page, err)
	}
}

func TestOpenRejectsHTMLScript(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html>blocked</html>")
	}))
	defer srv.Close()
	_, _, err := Open(context.Background(), config.Site{Kind: config.KindFongMi, Type: 3, API: srv.URL + "/entry.js"}, "")
	if err == nil || !strings.Contains(err.Error(), srv.URL+"/entry.js") || !strings.Contains(err.Error(), "HTTP 200") || !strings.Contains(err.Error(), "HTML") {
		t.Fatalf("error: %v", err)
	}
}

func TestOpenReusesProbedScriptWithoutDoubleFetch(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/spider.js" {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, `import {Spider} from 'catvod'; export default class Demo extends Spider { homeVideoContent(){return {list:[{vod_id:'1',vod_name:'示例片'}]}} }`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	s, _, err := Open(context.Background(), config.Site{Kind: config.KindFongMi, Type: 3, API: srv.URL + "/spider.js"}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if hits.Load() != 1 {
		t.Fatalf("probed FongMi script was downloaded %d times, want 1", hits.Load())
	}
}

func TestOpenCatVodScript(t *testing.T) {
	const script = `export function __jsEvalReturn() {
  return {
    async init() {},
    async home() { return JSON.stringify({class: [{type_id: "9", type_name: "剧集"}]}); },
    async category() { return JSON.stringify({list: [{vod_id: "3", vod_name: "示例"}]}); }
  };
}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, script)
	}))
	defer srv.Close()
	// A CatVodOpen script arrives classified as a FongMi candidate; Open must
	// detect __jsEvalReturn and route it to the CatVod entry.
	s, categories, err := Open(context.Background(), config.Site{Kind: config.KindFongMi, Type: 3, API: srv.URL + "/spider.js"}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(categories) != 1 || categories[0].ID != "9" {
		t.Fatalf("categories: %+v", categories)
	}
	page, err := s.Category(context.Background(), "9", 1)
	if err != nil || len(page.Videos) != 1 || page.Videos[0].ID != "3" {
		t.Fatalf("page: %+v, %v", page, err)
	}
}

func TestOpenDetectsCatVodExport(t *testing.T) {
	const catvod = `function makeSpider() {
  return {home() {return {class: [{type_id: "catvod", type_name: "CatVod"}]};}};
}
export {makeSpider as __jsEvalReturn};`
	const fongmi = `import {Spider} from 'catvod';
/* export function __jsEvalReturn() {} */
export default class Demo extends Spider {
  homeContent() {return {class: [{type_id: "fongmi", type_name: "FongMi"}]};}
}`
	const staticDrpy = `export default class Engine {
  static init(ext) {this.label = ext;}
  static home() {return JSON.stringify({class: [{type_id: this.label, type_name: this.label}]});}
}`
	const drpy = `// export function __jsEvalReturn() {}
export default {
  init() {},
  home() {return JSON.stringify({class: [{type_id: "drpy2", type_name: "drpy2"}]});}
};`
	for _, tc := range []struct {
		name   string
		file   string
		ext    string
		script string
		want   string
	}{
		{name: "FongMi with marker in comment", file: "entry.js", script: fongmi, want: "fongmi"},
		{name: "drpy2 with marker in comment", file: "drpy2.js", script: drpy, want: "drpy2"},
		{name: "drpy2 with static methods", file: "drpy2.js", ext: "drpy2", script: staticDrpy, want: "drpy2"},
		{name: "old drpy2 fallback with marker in comment", file: "entry.js", script: drpy, want: "drpy2"},
		{name: "long drpy2 URL with marker in comment", file: strings.Repeat("a", 1024) + "drpy2.js", script: drpy, want: "drpy2"},
		{name: "long FongMi URL with marker in comment", file: strings.Repeat("b", 1024) + ".js", script: fongmi, want: "fongmi"},
		{name: "CatVod built-in asset fallback", file: "entry.js", script: `import {net} from "assets://js/lib/catvod.js";` + catvod, want: "catvod"},
		{name: "CatVod star re-export", file: "entry.js", script: `export * from './impl.js';`, want: "catvod"},
		{name: "CatVod star re-export with drpy filename", file: "catvod-drpy.js", script: `export * from './impl.js';`, want: "catvod"},
		{name: "CatVod with drpy filename", file: "catvod-drpy.js", script: catvod, want: "catvod"},
		{name: "CatVod with JS ext", file: "entry.js", ext: "./options.js", script: catvod, want: "catvod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var evaluations atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/config.json":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"video":{"sites":[{"key":"demo","name":"Demo","type":3,"api":%q,"ext":%q}]}}`, "./"+tc.file, tc.ext)
				case "/" + tc.file:
					w.Header().Set("Content-Type", "text/javascript")
					fmt.Fprintf(w, "req(%q);\n%s", "http://"+r.Host+"/evaluate", tc.script)
				case "/impl.js":
					w.Header().Set("Content-Type", "text/javascript")
					fmt.Fprint(w, `import {net} from "catvod";`, catvod)
				case "/evaluate":
					evaluations.Add(1)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			ctx := context.Background()
			cfg, err := config.Load(ctx, srv.URL+"/config.json", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Sites) != 1 {
				t.Fatalf("sites = %+v, want one site", cfg.Sites)
			}
			session, categories, err := Open(ctx, cfg.Sites[0], "")
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if len(categories) != 1 || string(categories[0].ID) != tc.want {
				t.Fatalf("categories = %+v, want a single category %q", categories, tc.want)
			}
			if evaluations.Load() != 1 {
				t.Fatalf("module evaluated %d times, want 1", evaluations.Load())
			}
		})
	}
}

func TestOpenUsesModuleOverride(t *testing.T) {
	const drpy = `// __jsEvalReturn is provided by a different adapter.
import {label} from 'catvod';
export default {
  init() {},
  home() {return JSON.stringify({class: [{type_id: label, type_name: label}]});}
};`
	const catvod = `export function __jsEvalReturn() {
  return {home() {return {class: [{type_id: "catvod", type_name: "CatVod"}]};}};
}`
	for _, tc := range []struct {
		name   string
		script string
	}{
		{name: "drpy2", script: drpy},
		{name: "catvod", script: catvod},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.NotFound(w, r)
			}))
			t.Cleanup(srv.Close)
			api := srv.URL + "/drpy2.js"
			assets := t.TempDir()
			manifest, err := json.Marshal(map[string]string{api: "local.js", "catvod": "label.js"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(assets, "modules.json"), manifest, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(assets, "local.js"), []byte(tc.script), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(assets, "label.js"), []byte(`export const label = "drpy2";`), 0600); err != nil {
				t.Fatal(err)
			}

			site := config.Site{Type: 3, API: api, Kind: config.Classify(3, api, "", "")}
			session, categories, err := Open(context.Background(), site, assets)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if len(categories) != 1 || string(categories[0].ID) != tc.name {
				t.Fatalf("categories = %+v, want a single category %q", categories, tc.name)
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("remote module fetched %d times, want 0", got)
			}
		})
	}
}

func TestOpenLargeDrpyEntryOnce(t *testing.T) {
	// Larger than the shared module cache limit, still a valid script.
	script := "/*" + strings.Repeat("x", 4<<20) + "*/" + `
export default {init() {}, home() {return '{"class":[]}';}};`
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, script)
	}))
	defer srv.Close()
	site := config.Site{Type: 3, Kind: config.KindDRPY2, API: srv.URL + "/drpy2.js"}
	session, _, err := Open(context.Background(), site, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if got := hits.Load(); got != 1 {
		t.Fatalf("entry fetched %d times, want 1", got)
	}
}

func TestOpenDrpyLocalCatVodAsset(t *testing.T) {
	const script = `import {label} from "assets://js/lib/catvod.js";
export default {
  init() {},
  home() {return JSON.stringify({class: [{type_id: label, type_name: label}]});}
};`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/drpy2.js" {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, script)
	}))
	defer srv.Close()
	site := config.Site{Kind: config.KindDRPY2, Type: 3, API: srv.URL + "/drpy2.js"}
	for _, name := range []string{"catvod.js", "js/lib/catvod.js"} {
		t.Run(name, func(t *testing.T) {
			assets := t.TempDir()
			file := filepath.Join(assets, name)
			if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(`export const label = "local";`), 0600); err != nil {
				t.Fatal(err)
			}
			session, categories, err := Open(context.Background(), site, assets)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if len(categories) != 1 || categories[0].ID != "local" {
				t.Fatalf("categories = %+v, want local asset", categories)
			}
		})
	}
}

func TestOpenCatVodAssetResolution(t *testing.T) {
	const drpy = `import {label} from "assets://js/lib/catvod.js";
export default {
  init() {},
  home() {return JSON.stringify({class: [{type_id: label, type_name: label}]});}
};`
	const inherited = `import {label} from "assets://js/lib/catvod.js";
class Base {
  static init() {}
  static home() {return JSON.stringify({class: [{type_id: label, type_name: label}]});}
}
export default class Engine extends Base {}`
	const filled = `import {label} from "assets://js/lib/catvod.js";
const engine = {};
export default engine;
engine.init = () => {};
engine.home = () => JSON.stringify({class: [{type_id: label, type_name: label}]});`
	namespace := strings.Replace(drpy, `import {label} from "assets://js/lib/catvod.js";`,
		`import * as dep from "assets://js/lib/catvod.js"; const label = dep.label;`, 1)
	const catvod = `import {net} from "assets://js/lib/catvod.js";
export function __jsEvalReturn() {
  return {home() {return {class: [{type_id: "catvod", type_name: typeof net.json}]};}};
}`
	const fongmi = `import {Spider} from "assets://js/lib/catvod.js";
export default class Demo extends Spider {
  homeContent() {return {class: [{type_id: "class", type_name: "Demo"}]};}
}`
	const indirectSpider = `import { Spider } from 'catvod';
class Base extends Spider {}
export default class Demo extends Base {
  homeContent() {return {class: [{type_id: "class", type_name: "Demo"}]};}
}`
	for _, tc := range []struct {
		name, entry, script, want string
		deps                      int32
	}{
		{"namespace with helper class", "entry.js", "class Helper extends Array {}\n" + namespace, "remote", 1},
		{"namespace static drpy", "entry.js", strings.NewReplacer("export default {", "export default class Engine {", "init() {},", "static init() {}", "home()", "static home()").Replace(namespace), "remote", 1},
		{"namespace named default", "entry.js", strings.Replace(namespace, "export default", "const engine =", 1) + "\nexport {engine as default};", "remote", 1},
		{"namespace sibling", "drpy2.js", namespace, "remote", 1},
		{"namespace sibling override", "entry.js", namespace, "override", 0},
		{"namespace local", "entry.js", namespace, "local", 0},
		{"namespace asset override", "entry.js", namespace, "asset", 0},
		{"namespace FongMi", "entry.js", strings.NewReplacer("{Spider}", "* as dep", "extends Spider", "extends dep.Spider").Replace(fongmi), "class", 0},
		{"indirect Spider", "drpy2.js", indirectSpider, "class", 0},
		{"indirect namespace Spider", "drpy2.js", strings.NewReplacer("{ Spider }", "* as dep", "extends Spider", "extends dep.Spider").Replace(indirectSpider), "class", 0},
		{"inherited methods generic entry", "entry.js", inherited, "remote", 1},
		{"inherited methods", "drpy2.js", inherited, "remote", 1},
		{"inherited methods with override", "drpy2.js", inherited, "asset", 0},
		{"filled object", "drpy2.js", filled, "remote", 1},
		{"filled object with override", "drpy2.js", filled, "asset", 0},
		{"sibling", "drpy2.js", drpy, "remote", 1},
		{"sibling override", "drpy2.js", drpy, "override", 0},
		{"local before sibling override", "drpy2.js", drpy, "local", 0},
		{"asset override before local", "drpy2.js", drpy, "asset", 0},
		{"generic entry", "entry.js", drpy, "remote", 1},
		{"comment", "entry.js", "// __jsEvalReturn\n" + drpy, "remote", 1},
		{"drpy comment", "drpy2.js", "// extends Spider\n" + drpy, "remote", 1},
		{"drpy string", "entry.js", `const text = "extends Spider";` + drpy, "remote", 1},
		{"CatVod identifier", "drpy2.js", `const defaultOptions = {};` + catvod, "catvod", 0},
		{"CatVod string", "entry.js", `const text = "export default {init(){}, home(){}}";` + catvod, "catvod", 0},
		{"fake import", "drpy2.js", `/* import {label} from "assets://js/lib/catvod.js"; */` + catvod, "catvod", 0},
		{"aliased import", "drpy2.js", strings.Replace(drpy, "{label}", "{label as value}", 1) + "\nconst label = value;", "remote", 1},
		{"uncached entry", "drpy2.js", "/*" + strings.Repeat("x", 4<<20) + "*/" + drpy, "remote", 1},
		{"CatVod alias with default", "drpy2.js", strings.Replace(catvod, "export function __jsEvalReturn", "function create", 1) + "\nexport {create as __jsEvalReturn}; export default {init(){},home(){}};", "catvod", 0},
		{"CatVod with drpy name", "drpy2.js", catvod, "catvod", 0},
		{"missing sibling", "drpy2.js", drpy, "", 1},
		{"FongMi overridden asset", "entry.js", fongmi, "class", 0},
		{"FongMi named default", "entry.js", strings.Replace(fongmi, "export default class", "class", 1) + "\nexport {Demo as default};", "class", 0},
		{"FongMi asset", "entry.js", fongmi, "class", 0},
		{"FongMi bare", "entry.js", strings.Replace(fongmi, "assets://js/lib/catvod.js", "catvod", 1), "class", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var entries, deps, evaluations, depEvaluations atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/javascript")
				switch r.URL.RequestURI() {
				case "/lib/" + tc.entry + "?v=1":
					entries.Add(1)
					fmt.Fprintf(w, "req(%q);\n%s", "http://"+r.Host+"/evaluate", tc.script)
				case "/evaluate":
					evaluations.Add(1)
				case "/evaluate-dep":
					depEvaluations.Add(1)
				case "/lib/catvod.js":
					deps.Add(1)
					if tc.want == "" {
						http.NotFound(w, r)
						return
					}
					fmt.Fprintf(w, `req(%q); export const label = "remote";`, "http://"+r.Host+"/evaluate-dep")
				default:
					t.Errorf("unexpected request %s", r.URL.RequestURI())
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			assets := t.TempDir()
			if tc.want == "override" || tc.want == "local" || tc.want == "asset" || tc.name == "FongMi overridden asset" {
				write := func(name, body string) {
					t.Helper()
					if err := os.WriteFile(filepath.Join(assets, name), []byte(body), 0600); err != nil {
						t.Fatal(err)
					}
				}
				manifest := map[string]string{srv.URL + "/lib/catvod.js": "dep.js"}
				write("dep.js", `export const label = "override";`)
				if tc.want != "override" {
					write("catvod.js", `export const label = "local";`)
				}
				if tc.want == "asset" || tc.name == "FongMi overridden asset" {
					manifest["assets://js/lib/catvod.js"] = "asset.js"
					write("asset.js", `export const label = "asset";`)
				}
				data, err := json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
				write("modules.json", string(data))
			}
			api := srv.URL + "/lib/" + tc.entry + "?v=1"
			site := config.Site{Type: 3, API: api, Kind: config.Classify(3, api, "", "")}
			session, categories, err := Open(context.Background(), site, assets)
			if err == nil {
				defer session.Close()
			}
			if entries.Load() != 1 || deps.Load() != tc.deps {
				t.Errorf("requests: entry %d, dependency %d, want 1 and %d", entries.Load(), deps.Load(), tc.deps)
			}
			if tc.want == "" {
				if evaluations.Load() != 0 || depEvaluations.Load() != 0 {
					t.Error("module evaluated despite failed link")
				}
				if err == nil || !strings.Contains(err.Error(), "404") {
					t.Fatalf("expected missing dependency error, got %v", err)
				}
				return
			}
			if evaluations.Load() != 1 || depEvaluations.Load() != tc.deps {
				t.Errorf("evaluations: entry %d, dependency %d, want 1 and %d", evaluations.Load(), depEvaluations.Load(), tc.deps)
			}
			if err != nil || len(categories) != 1 || string(categories[0].ID) != tc.want {
				t.Fatalf("categories = %+v, err = %v, want %s", categories, err, tc.want)
			}
		})
	}
}

func TestOpenDoesNotRetryEvaluatedScript(t *testing.T) {
	var runs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/entry.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprintf(w, `import {net} from "assets://js/lib/catvod.js";
req(%q);
throw new SyntaxError("runtime failure");
export default {};`, "http://"+r.Host+"/run")
		case "/run":
			runs.Add(1)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	site := config.Site{Kind: config.KindDRPY2, Type: 3, API: srv.URL + "/entry.js"}
	if session, _, err := Open(context.Background(), site, ""); err == nil {
		session.Close()
		t.Fatal("expected runtime error")
	}
	if runs.Load() != 1 {
		t.Fatalf("entry ran %d times", runs.Load())
	}
}

func TestOpenDoesNotRetryUnrelatedLinkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/entry.js":
			fmt.Fprint(w, `import {net} from "assets://js/lib/catvod.js";
import {missing} from "./other.js";
export default {};`)
		case "/other.js":
			fmt.Fprint(w, `export const present = true;`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	site := config.Site{Kind: config.KindDRPY2, Type: 3, API: srv.URL + "/entry.js"}
	if session, _, err := Open(context.Background(), site, ""); err == nil {
		session.Close()
		t.Fatal("expected missing import error")
	}
}

func TestInvalidClassDoesNotFetchHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/entry.js" {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, `export default class Unrelated {}`)
	}))
	defer srv.Close()
	site := config.Site{Kind: config.KindFongMi, Type: 3, API: srv.URL + "/entry.js"}
	if session, _, err := Open(context.Background(), site, ""); err == nil {
		session.Close()
		t.Fatal("expected invalid Spider subclass error")
	}
}
