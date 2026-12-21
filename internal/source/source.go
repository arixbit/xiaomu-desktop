// Package source opens a configured site with the matching script adapter.
package source

import (
	"context"
	"net/url"
	"path"
	"strings"

	"github.com/arixbit/xiaomu-desktop/internal/alist"
	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/fongmi"
	"github.com/arixbit/xiaomu-desktop/internal/pan"
	"github.com/arixbit/xiaomu-desktop/internal/xbpq"
)

// Session is the shared surface of all site adapters.
type Session = catalog.SiteSession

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
	if site.Kind == config.KindFongMi || site.Kind == config.KindCatVod ||
		(site.Kind == config.KindDRPY2 && site.Type == 3 && scriptURL(site.API) && !strings.HasPrefix(site.API, "assets://")) {
		return fongmi.Open(ctx, site, assets)
	}
	return catalog.Open(ctx, site, assets)
}

func scriptURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.EqualFold(path.Ext(u.Path), ".js")
}
