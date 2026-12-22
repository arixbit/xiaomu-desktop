package main

import (
	"context"
	"errors"
	"slices"

	"github.com/arixbit/xiaomu-desktop/internal/config"
)

func (a *app) openSourceBackupDialog(live bool) {
	if a.route() != routeSources {
		return
	}
	if live {
		a.openLiveDialog()
		a.live.importBackup = true
		a.live.input = ""
		a.live.importName = ""
		return
	}
	a.openImportDialog()
	a.browser.importBackup = true
	a.browser.importURL, a.browser.importAssets, a.browser.importName = "", "", ""
	a.browser.importAdvanced = false
}

func (a *app) canApplySourceProfile() bool {
	return a.route() == routeSources && a.player == nil &&
		!a.running(jobConfig) && !a.running(jobLive)
}

func (a *app) activateSourceProfile(live bool, profile sourceProfile) {
	if !a.canApplySourceProfile() || profile.URL == "" {
		return
	}
	a.sourcesSwitchingURL = profile.URL
	if live {
		a.activateLiveProfile(profile)
		return
	}
	a.run(jobSourceProfile, "启用影视配置", func(ctx context.Context) (jobResult, error) {
		doc, err := config.Read(ctx, profile.URL, nil)
		if err != nil {
			return jobResult{}, err
		}
		if len(doc.Sites) == 0 && len(doc.Lines) == 0 {
			return jobResult{}, errors.New("这个地址里没有影视站点或多仓入口")
		}
		return jobResult{apply: func() {
			if a.sourcesSwitchingURL == profile.URL {
				a.sourcesSwitchingURL = ""
			}
			if !a.canApplySourceProfile() {
				return
			}
			if err := a.persistSourceSelection(false, profile); err != nil {
				a.status = jobError("启用影视配置", err)
				return
			}
			a.browser.assets = profile.Assets
			a.clearSiteHealth()
			a.showFailedSites = false
			if a.sourcesSiteFilter == 3 {
				a.sourcesSiteFilter = 0
			}
			a.applyLibraryConfigMode(profile.URL, doc, nil, nil, nil, true)
			a.setNotice("已启用影视配置")
			if a.persist {
				if err := a.saveConfigCache(); err != nil {
					a.status = jobError("保存影视配置缓存", err)
				}
			}
		}}, nil
	}, func(err error) {
		if a.sourcesSwitchingURL == profile.URL {
			a.sourcesSwitchingURL = ""
		}
		a.status = jobError("启用影视配置", err)
	})
}

func (a *app) activateLiveProfile(profile sourceProfile) {
	a.run(jobSourceProfile, "启用直播源", func(ctx context.Context) (jobResult, error) {
		doc, err := config.Load(ctx, profile.URL, "", nil)
		if err != nil {
			return jobResult{}, err
		}
		for index, source := range doc.Lives {
			playlist, err := config.LivePlaylist(ctx, source, nil)
			if err != nil || len(playlist.Channels) == 0 {
				continue
			}
			// Keep the first usable list as the default after restart.
			sources := slices.Clone(doc.Lives)
			copy(sources[1:index+1], sources[:index])
			sources[0] = source
			return jobResult{apply: func() {
				if a.sourcesSwitchingURL == profile.URL {
					a.sourcesSwitchingURL = ""
				}
				if !a.canApplySourceProfile() {
					return
				}
				if err := a.persistSourceSelection(true, profile); err != nil {
					a.status = jobError("启用直播源", err)
					return
				}
				a.setLiveImport(profile.URL, sources)
				if key := liveSourceCacheKey(source); key != "" {
					a.setActiveLiveChannelCache(key, playlist.Channels)
					a.setActiveLiveEPGCache(key, playlist.EPG)
				}
				a.applyLivePlaylist(0, playlist.Channels, playlist.EPG)
				a.setNotice("已启用直播源")
				if a.persist {
					if err := a.saveLiveCache(); err != nil {
						a.status = jobError("保存直播源缓存", err)
					}
				}
			}}, nil
		}
		return jobResult{}, errors.New("该地址未能加载任何直播频道")
	}, func(err error) {
		if a.sourcesSwitchingURL == profile.URL {
			a.sourcesSwitchingURL = ""
		}
		a.status = jobError("启用直播源", err)
	})
}
