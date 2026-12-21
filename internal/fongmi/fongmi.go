// Package fongmi adapts FongMi class spiders and CatVodOpen
// __jsEvalReturn scripts to the catalog data model.
package fongmi

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/drpy"
)

// Session owns one script spider. Its methods serialize access to QuickJS.
type Session struct {
	mu     sync.Mutex
	engine *drpy.Engine
	home   catalog.Page
	label  string // "fongmi" or "catvod", for error messages
}

// Inspect the namespace in the same runtime as the selected adapter. QuickJS
// resolves re-exports and evaluates the entry only once, even for large scripts.
const scriptKind = `
import * as entry from %s;
export default {
  kind() {
    if (typeof entry.__jsEvalReturn === 'function') return 'catvod';
    const Engine = entry.default;
    if (typeof Engine !== 'function') return 'drpy2';
    // A drpy engine can expose its methods on the class itself.
    if (typeof Engine.init === 'function' && typeof Engine.home === 'function') return 'drpy2';
    return 'fongmi';
  }
};
`

var defaultObject = regexp.MustCompile(`\bexport\s+default\s*\{`)
var drpyInit = regexp.MustCompile(`\binit\s*(?:\(|:)`)
var drpyHome = regexp.MustCompile(`\bhome\s*(?:\(|:)`)

// Imports link before we can inspect the module namespace. Keep the legacy
// drpy entry hints for dependency lookup only, never for adapter selection.
func usesDrpyAssets(site config.Site, src string) bool {
	// drpy requires a default export. A named-only CatVod entry can
	// still have a drpy filename or a JS rule extension.
	if site.Kind == config.KindCatVod || !strings.Contains(src, "default") || strings.Contains(src, "extends Spider") {
		return false
	}
	if site.Kind == config.KindDRPY2 || config.Classify(site.Type, site.API, site.Ext, src) == config.KindDRPY2 {
		return true
	}
	return defaultObject.MatchString(src) ||
		(strings.Contains(src, "export default") && drpyInit.MatchString(src) && drpyHome.MatchString(src))
}

// Open loads a script, initializes its adapter and reads categories.
func Open(ctx context.Context, site config.Site, assets string) (catalog.SiteSession, []catalog.Category, error) {
	if site.Kind != config.KindFongMi && site.Kind != config.KindCatVod && site.Kind != config.KindDRPY2 {
		return nil, nil, fmt.Errorf("fongmi: unsupported site kind %s", site.Kind)
	}
	if site.API == "" {
		return nil, nil, fmt.Errorf("fongmi: site has no script URL")
	}
	key, _ := json.Marshal(site.Key)
	api, _ := json.Marshal(site.API)
	shim := fmt.Sprintf(catvodModule, key)
	probe := site.API + "#xiaomu-kind"
	eng, err := drpy.Open(drpy.Options{
		AssetsDir: assets,
		Modules: map[string]string{
			probe:                       fmt.Sprintf(scriptKind, api),
			site.API + "#xiaomu-fongmi": fmt.Sprintf(spiderWrapper, api),
			site.API + "#xiaomu-catvod": fmt.Sprintf(catvodWrapper, api),
		},
		FallbackModules: map[string]string{
			"catvod":                    shim,
			"assets://js/lib/catvod.js": `export * from 'catvod';`,
		},
		PreferSiblingAssets: func(name, src string) bool {
			return name == site.API && usesDrpyAssets(site, src)
		},
	})
	if err != nil {
		return nil, nil, err
	}
	if err := eng.LoadContext(ctx, probe); err != nil {
		eng.Close()
		return nil, nil, err
	}
	label, err := eng.Call(ctx, "kind")
	if err != nil {
		eng.Close()
		return nil, nil, err
	}
	site.Kind = config.Kind(label)
	if site.Kind == config.KindDRPY2 {
		return catalog.OpenDRPY(ctx, site, eng)
	}
	s := &Session{engine: eng, label: label}
	if err := eng.LoadContext(ctx, site.API+"#xiaomu-"+label); err != nil {
		s.Close()
		return nil, nil, fmt.Errorf("%s: load %s: %w", label, site.API, err)
	}
	var ext any = site.Ext
	if strings.HasPrefix(strings.TrimSpace(site.Ext), "{") || strings.HasPrefix(strings.TrimSpace(site.Ext), "[") {
		if err := json.Unmarshal([]byte(site.Ext), &ext); err != nil {
			s.Close()
			return nil, nil, fmt.Errorf("%s: invalid ext JSON: %w", label, err)
		}
	}
	initArg := ext
	if site.Kind == config.KindCatVod {
		initArg = map[string]any{"stype": 3, "skey": site.Key, "ext": ext}
	}
	if _, err := eng.CallAwait(ctx, "init", initArg); err != nil {
		s.Close()
		return nil, nil, fmt.Errorf("%s: initialize %s: %w", label, site.API, err)
	}
	raw, err := eng.CallAwait(ctx, "home", false)
	if err != nil {
		s.Close()
		return nil, nil, fmt.Errorf("%s: home %s: %w", label, site.API, err)
	}
	var home struct {
		Categories []catalog.Category `json:"class"`
	}
	if err := json.Unmarshal([]byte(raw), &home); err != nil {
		s.Close()
		return nil, nil, fmt.Errorf("%s: categories %s: %w", label, site.API, err)
	}
	s.home, _ = s.readPage(raw, 1, nil) // A class spider may include home videos here.
	return s, home.Categories, nil
}

// Home reads recommendations independently of category browsing.
func (s *Session) Home(ctx context.Context) (catalog.Page, error) {
	if len(s.home.Videos) > 0 {
		return s.home, ctx.Err()
	}
	raw, err := s.call(ctx, "homeVod")
	return s.readPage(raw, 1, err)
}

// Close releases the script runtime.
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.engine != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = s.engine.CallAwait(ctx, "destroy")
		cancel()
		_ = s.engine.Close()
		s.engine = nil
	}
}

func (s *Session) call(ctx context.Context, name string, args ...any) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.engine == nil {
		return "", fmt.Errorf("%s: site is closed", s.label)
	}
	return s.engine.CallAwait(ctx, name, args...)
}

// Category returns one page of videos.
func (s *Session) Category(ctx context.Context, id string, page int) (catalog.Page, error) {
	raw, err := s.call(ctx, "category", id, page, false, map[string]any{})
	return s.readPage(raw, page, err)
}

// Search returns one page of matching videos.
func (s *Session) Search(ctx context.Context, query string, page int) (catalog.Page, error) {
	raw, err := s.call(ctx, "search", query, false, page)
	return s.readPage(raw, page, err)
}

func (s *Session) readPage(raw string, page int, err error) (catalog.Page, error) {
	if err != nil {
		return catalog.Page{}, err
	}
	out, err := catalog.DecodePage([]byte(raw), page)
	if err != nil {
		return catalog.Page{}, fmt.Errorf("%s: video list: %w", s.label, err)
	}
	if len(out.Videos) == 0 {
		out.Videos = nil
	}
	return out, nil
}

// Detail reads the sources and episodes for one video.
func (s *Session) Detail(ctx context.Context, id string) (catalog.Detail, error) {
	raw, err := s.call(ctx, "detail", id)
	if err != nil {
		return catalog.Detail{}, err
	}
	detail, found, err := catalog.DecodeDetail([]byte(raw))
	if err != nil {
		return catalog.Detail{}, fmt.Errorf("%s: detail: %w", s.label, err)
	}
	if !found {
		return catalog.Detail{}, fmt.Errorf("%s: site returned no detail", s.label)
	}
	if len(detail.Sources) == 0 {
		return catalog.Detail{}, fmt.Errorf("%s: video has no playable episodes", s.label)
	}
	return detail, nil
}

// Play resolves one episode to a direct HTTP media URL.
func (s *Session) Play(ctx context.Context, source string, episode catalog.Episode) (catalog.Playback, error) {
	raw, err := s.call(ctx, "play", source, episode.ID, []string{})
	if err != nil {
		return catalog.Playback{}, err
	}
	return catalog.ReadPlayback(raw)
}

const spiderWrapper = `
import { Spider } from 'catvod';
import Entry from %s;
if (typeof Entry !== 'function' || !(Entry.prototype instanceof Spider)) {
  throw new TypeError('FongMi script must export a class extending Spider');
}
const spider = new Entry();
async function output(value) {
  const result = await value;
  if (!result || typeof result !== 'object') throw new TypeError('FongMi method must return an object');
  return JSON.stringify(result);
}
export default {
  async init(ext) { await spider.init(ext); return ''; },
  async home(filter) { return output(spider.homeContent(filter)); },
  async homeVod() { return output(spider.homeVideoContent()); },
  async category(id, page, filter, extend) { return output(spider.categoryContent(id, String(page), filter, extend)); },
  async search(query, quick, page) { return output(spider.searchContent(query, quick, String(page))); },
  async detail(id) { return output(spider.detailContent([id])); },
  async play(flag, id, vipFlags) { return output(spider.playerContent(flag, id, vipFlags)); },
  async destroy() { await spider.destroy(); return ''; }
};
`

// CatVodOpen scripts export __jsEvalReturn() instead of a Spider subclass.
// Call it directly and adapt the returned object's methods, which already
// match the TVBox spider surface; results may be JSON strings or objects.
const catvodWrapper = `
import { __jsEvalReturn } from %s;
if (typeof __jsEvalReturn !== 'function') {
  throw new TypeError('CatVodOpen script must export __jsEvalReturn()');
}
const spider = __jsEvalReturn();
if (!spider || typeof spider !== 'object') {
  throw new TypeError('__jsEvalReturn() must return a spider object');
}
async function output(value) {
  const result = await value;
  if (typeof result === 'string') return result;
  if (!result || typeof result !== 'object') throw new TypeError('CatVodOpen method must return a JSON string or object');
  return JSON.stringify(result);
}
export default {
  async init(config) { if (spider.init) await spider.init(config); return ''; },
  async home(filter) { return output(spider.home(filter)); },
  async homeVod() { return spider.homeVod ? output(spider.homeVod()) : JSON.stringify({list: []}); },
  async category(id, page, filter, extend) { return output(spider.category(id, String(page), filter, extend)); },
  async search(query, quick, page) { return output(spider.search(query, quick, String(page))); },
  async detail(id) { return output(spider.detail(id)); },
  async play(flag, id, vipFlags) { return output(spider.play(flag, id, vipFlags)); },
  async destroy() { if (spider.destroy) await spider.destroy(); return ''; }
};
`

// This is a small compatibility surface for class spiders using the common
// catvod text/JSON request methods. Native Android services are not emulated.
const catvodModule = `
const siteKey = %s;
const unsupported = name => { throw new Error('FongMi host capability unavailable: ' + name); };
export class Spider {
  constructor() { this.siteKey = siteKey; this.net = net; this.local = local; this.js = js; }
  init(ext) {}
  homeContent(filter) { return {class: []}; }
  homeVideoContent() { return {list: []}; }
  categoryContent(tid, pg, filter, extend) { return {list: []}; }
  detailContent(ids) { return {list: []}; }
  searchContent(key, quick, pg) { return {list: []}; }
  playerContent(flag, id, vipFlags) { return {}; }
  destroy() {}
  proxyUrl() { unsupported('proxyUrl'); }
}
export const net = {
  async req(url, options = {}) {
    try {
      const opts = options || {};
      if (opts.buffer) unsupported('binary response');
      const response = globalThis.req(String(url), {method: opts.method || 'GET', headers: opts.headers || {}, body: opts.body ?? opts.data ?? ''});
      return {code: response.code || 200, headers: response.headers || {}, content: response.content || ''};
    } catch (error) {
      return {code: '', headers: {}, content: '', error: String(error)};
    }
  },
  async json(url, options = {}) {
    const response = await net.req(url, options);
    if (response.error) throw new Error(response.error);
    if (response.code < 200 || response.code >= 300) throw new Error('HTTP ' + response.code + ': ' + url);
    return JSON.parse(response.content);
  },
  getUserAgent() { return 'xiaomu/0.0.1'; },
  sleep() { unsupported('net.sleep'); },
  session() { unsupported('net.session'); }
};
export const local = {
  get(key, fallback = null) {
    const raw = globalThis.local.get(String(key));
    if (!raw) return fallback;
    try { return JSON.parse(raw); } catch (_) { return raw; }
  },
  set(key, value) { globalThis.local.set(String(key), JSON.stringify(value)); },
  delete(key) { globalThis.local.delete(String(key)); }
};
export const js = {eval(source) { return globalThis.eval(String(source)); }};
export const joinUrl = (base, ref) => globalThis.joinUrl(base, ref);
export const page = (items, pg, limit, total) => {
  pg = Math.max(1, Number(pg));
  if (total == null) { total = items.length; items = items.slice((pg - 1) * limit, pg * limit); }
  return {list: items, page: pg, pagecount: Math.max(1, Math.ceil(total / limit)), limit, total};
};
export const htmlQuery = () => unsupported('htmlQuery');
export const md5X = () => unsupported('md5X');
export const sha256X = () => unsupported('sha256X');
export const proxyUrl = () => unsupported('proxyUrl');
export const openWeb = () => unsupported('openWeb');
export const s2t = value => value;
export const t2s = value => value;
export const link = (name, target) => '[a=cr:' + JSON.stringify(target) + '/]' + name + '[/a]';
`
