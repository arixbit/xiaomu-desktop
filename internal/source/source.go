// Package source opens a configured site with the matching script adapter.
package source

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/arixbit/xiaomu-desktop/internal/alist"
	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/drpy"
	"github.com/arixbit/xiaomu-desktop/internal/fongmi"
	"github.com/arixbit/xiaomu-desktop/internal/pan"
	"github.com/arixbit/xiaomu-desktop/internal/xbpq"
)

// Session is the shared surface of the drpy2, CMS and FongMi adapters.
type Session interface {
	Home(context.Context) (catalog.Page, error)
	Category(context.Context, string, int) (catalog.Page, error)
	Search(context.Context, string, int) (catalog.Page, error)
	Detail(context.Context, string) (catalog.Detail, error)
	Play(context.Context, string, catalog.Episode) (catalog.Playback, error)
	Close()
}

// Home reads a site's recommendations, falling back to its first categories
// when the site does not provide a home feed. It returns the category ID when
// a fallback provided the results, so callers can request the next page.
func Home(ctx context.Context, session Session, categories []catalog.Category) (catalog.Page, catalog.ID, error) {
	page, err := session.Home(ctx)
	if len(page.Videos) > 0 {
		return page, "", nil
	}
	for _, category := range categories[:min(3, len(categories))] {
		if ctx.Err() != nil {
			return catalog.Page{}, "", ctx.Err()
		}
		page, err = session.Category(ctx, string(category.ID), 1)
		if len(page.Videos) > 0 {
			return page, category.ID, nil
		}
	}
	return page, "", err
}

// OpenContent opens a site for search or detail without requesting optional
// CMS categories. Script adapters still perform their normal initialization.
func OpenContent(ctx context.Context, site config.Site, assets string) (Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch site.Kind {
	case config.KindJSON, config.KindXML:
		return catalog.OpenCMS(site)
	case config.KindPanWeb:
		return pan.OpenWebSiteContent(site)
	}
	session, _, err := Open(ctx, site, assets)
	return session, err
}

// Open inspects type-3 script candidates before choosing an adapter.
func Open(ctx context.Context, site config.Site, assets string) (Session, []catalog.Category, error) {
	switch site.Kind {
	case config.KindXBPQ:
		return xbpq.Open(ctx, site)
	case config.KindAList:
		return alist.Open(ctx, site)
	case config.KindPanShare:
		return pan.OpenShareList(ctx, site)
	case config.KindPanWeb:
		return pan.OpenWebSite(ctx, site)
	}
	if scriptURL(site.API) && (site.Kind == config.KindFongMi ||
		(site.Kind == config.KindDRPY2 && site.Type == 3 && !strings.HasPrefix(site.API, "assets://"))) {
		source, err := readScript(ctx, site.API, assets)
		if err != nil {
			return nil, nil, fmt.Errorf("识别站点脚本 %s 失败：%w", site.API, err)
		}
		if strings.Contains(source, "__jsEvalReturn") {
			candidate := site
			candidate.Kind = config.KindCatVod
			session, categories, err := fongmi.Open(ctx, candidate, assets)
			// An entry or shim link failure leaves the legacy adapter a
			// chance to load the script before any top-level code has run.
			if !errors.Is(err, fongmi.ErrCatVodLink) {
				return session, categories, err
			}
		}
		if site.Kind == config.KindFongMi &&
			(config.Classify(site.Type, site.API, site.Ext, source) == config.KindDRPY2 || drpyObjectExport(source)) {
			site.Kind = config.KindDRPY2
		}
	}
	if site.Kind == config.KindFongMi || site.Kind == config.KindCatVod {
		return fongmi.Open(ctx, site, assets)
	}
	return catalog.Open(ctx, site, assets)
}

func readScript(ctx context.Context, api, assets string) (string, error) {
	if source, ok, err := drpy.ModuleOverride(assets, api); ok || err != nil {
		return source, err
	}
	if strings.HasPrefix(api, "http://") || strings.HasPrefix(api, "https://") {
		return drpy.FetchCachedModule(ctx, api)
	}
	res, err := config.HTTPFetcher(nil)(ctx, api)
	if err != nil {
		return "", err
	}
	if res.Status < 200 || res.Status >= 300 {
		return "", fmt.Errorf("HTTP %d (Content-Type %q)", res.Status, res.ContentType)
	}
	source := string(res.Body)
	contentType := strings.ToLower(res.ContentType)
	if strings.HasPrefix(strings.TrimLeft(source, "\ufeff \t\r\n"), "<") || strings.Contains(contentType, "html") {
		return "", fmt.Errorf("返回 HTML，不是 JavaScript（HTTP %d，Content-Type %q）", res.Status, res.ContentType)
	}
	if strings.Contains(contentType, "json") {
		return "", fmt.Errorf("返回 JSON，不是 JavaScript（HTTP %d，Content-Type %q）", res.Status, res.ContentType)
	}
	return source, nil
}

func scriptURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.EqualFold(path.Ext(u.Path), ".js")
}

var drpyMethods = regexp.MustCompile(`\b(?:init|home)\s*(?:\(|:)`)
var defaultObject = regexp.MustCompile(`\bexport\s+default\s*\{`)

func drpyObjectExport(source string) bool {
	if strings.Contains(source, "extends Spider") {
		return false
	}
	// Minified drpy2 scripts may encode every method key as a hex escape.
	if defaultObject.MatchString(source) {
		return true
	}
	if !strings.Contains(source, "export default") {
		return false
	}
	// A drpy2 entry exports methods named init/home; a class spider exports
	// homeContent/categoryContent and derives from Spider.
	methods := drpyMethods.FindAllString(source, -1)
	hasInit, hasHome := false, false
	for _, method := range methods {
		if strings.HasPrefix(method, "init") {
			hasInit = true
		}
		if strings.HasPrefix(method, "home") {
			hasHome = true
		}
	}
	return hasInit && hasHome
}
