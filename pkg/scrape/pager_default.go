// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package scrape

import (
	"context"
	"log/slog"
	"time"

	"github.com/cocomhub/download-manager/pkg/logutil"
	"github.com/cocomhub/sproxy/pkg/pipe"
)

// DefaultPager implements Pager with retry, dynamic tail refresh, maxEmptyPages break,
// and firstFailedPage tracking.
type DefaultPager struct{}

func NewDefaultPager() *DefaultPager {
	return &DefaultPager{}
}

// pageState holds all mutable state for a pagination run.
type pageState struct {
	page            int
	pagesScanned    int
	itemsBuilt      int
	detectedPages   int
	firstFailedPage int
	emptyPages      int
	refreshCount    int
	maxRetries      int
	maxEmpty        int
	maxRefresh      int
	maxPages        int
	mode            Mode
	canceled        bool
}

func newPageState(opts Options) *pageState {
	page := opts.StartPage
	if page <= 0 {
		page = 1
	}
	return &pageState{
		page:          page,
		detectedPages: -1,
		maxRetries:    defaultPositive(opts.MaxRetries, 3),
		maxEmpty:      defaultPositive(opts.MaxEmptyPages, 3),
		maxRefresh:    defaultPositive(opts.MaxTailRefresh, 5),
		maxPages:      opts.MaxPages,
		mode:          opts.Mode,
	}
}

func defaultPositive(v, d int) int {
	if v <= 0 {
		return d
	}
	return v
}

// processAction signals what the main loop should do next.
type processAction int

const (
	actionContinue processAction = iota
	actionBreak
	actionReturn
)

func (st *pageState) result(all []any) Result {
	return Result{
		Items:          all,
		AllSucceeded:   !st.canceled && st.firstFailedPage == 0,
		LastFailedPage: st.firstFailedPage,
		DetectedPages:  st.detectedPages,
		PagesScanned:   st.pagesScanned,
		ItemsBuilt:     st.itemsBuilt,
	}
}

func (st *pageState) recordFailure() {
	if st.firstFailedPage == 0 {
		st.firstFailedPage = st.page
	}
}

func (st *pageState) detectPages(hooks PageHooks, html string) {
	if st.detectedPages != -1 {
		return
	}
	st.detectedPages = hooks.ParseTotalPages(html)
	if st.detectedPages < 0 {
		st.detectedPages = -1 // 未知总数：保留 -1，由 MaxPages/空页/失败边界停止
	}
}

// advance increments the page and checks boundaries. It returns true when
// the loop should continue, or false when pagination is exhausted.
func (st *pageState) advance(hooks PageHooks) bool {
	st.page++
	if st.maxPages > 0 && st.page > st.maxPages {
		slog.Info("Pager: reached max pages cap (incomplete, will resume from next page)", "page", st.page-1, "max_pages", st.maxPages)
		// max_pages 截断 ≠ 干净完成：记录续传点（下一页），下次启动从该页继续全量扫描。
		// 若此处不记录，scrape 会判定 AllSucceeded=true → tracker MarkFullSucceeded →
		// 下次启动进入增量模式从 page=1 扫 → 已登记页全已知立即停止 → 新增页永远扫不到。
		st.firstFailedPage = st.maxPages + 1
		return false
	}
	if st.detectedPages > 0 && st.page > st.detectedPages {
		if st.mode == ModeFull && st.refreshCount < st.maxRefresh {
			newDetected := hooks.ParseTotalPages(hooks.BuildPageURL(1))
			if newDetected > st.detectedPages {
				slog.Info("Pager: detected page growth, extending scan", "old", st.detectedPages, "new", newDetected)
				st.detectedPages = newDetected
				st.refreshCount++
				return true
			}
		}
		return false
	}
	return true
}

// processItems runs ProcessItems and determines whether the loop should
// continue, break, or return (when failures exist at a terminal state).
func (st *pageState) processItems(hooks PageHooks, items any, all *[]any) processAction {
	pageNew, allKnown := hooks.ProcessItems(items)
	if len(pageNew) > 0 {
		*all = append(*all, pageNew...)
		st.emptyPages = 0
		st.itemsBuilt += len(pageNew)
	} else {
		st.emptyPages++
	}

	if allKnown {
		if st.firstFailedPage > 0 {
			return actionReturn
		}
		return actionBreak
	}

	if st.mode == ModeIncremental && st.emptyPages >= st.maxEmpty {
		if st.firstFailedPage > 0 {
			return actionReturn
		}
		return actionBreak
	}

	return actionContinue
}

// Run scrapes pages with retry, dynamic tail refresh, maxEmptyPages break,
// and firstFailedPage tracking.
func (p *DefaultPager) Run(ctx context.Context, hooks PageHooks, opts Options) Result {
	var all []any
	st := newPageState(opts)

	for {
		action := p.processPage(ctx, hooks, st, &all)
		if action == actionReturn {
			return st.result(all)
		}
		if action == actionBreak {
			break
		}
	}

	return st.result(all)
}

// processPage handles one page iteration: scrape, parse, process, advance.
func (p *DefaultPager) processPage(ctx context.Context, hooks PageHooks, st *pageState, all *[]any) processAction {
	if ctx.Err() != nil {
		st.canceled = true
		return actionReturn
	}

	url := hooks.BuildPageURL(st.page)

	html, err := scrapeWithRetry(ctx, hooks, url, st.maxRetries, st.page)
	if err != nil {
		st.recordFailure()
		slog.Error("Pager: scrape failed after max retries", "page", st.page, logutil.LogKeyURL, url, logutil.LogKeyError, err)
		if st.advance(hooks) {
			return actionContinue
		}
		return actionBreak
	}

	st.detectPages(hooks, html)

	items, err := parseWithRetry(ctx, hooks, url, html, st.maxRetries, st.page)
	if err != nil {
		st.recordFailure()
		slog.Error("Pager: parse failed after max retries", "page", st.page, logutil.LogKeyURL, url, logutil.LogKeyError, err)
		if st.advance(hooks) {
			return actionContinue
		}
		return actionBreak
	}

	if items == nil {
		return actionBreak
	}

	action := st.processItems(hooks, items, all)
	if action != actionContinue {
		return action
	}
	st.pagesScanned++
	slog.Info("Pager: page processed",
		"page", st.page,
		logutil.LogKeyURL, url,
		"new_items", st.itemsBuilt)

	if st.advance(hooks) {
		return actionContinue
	}
	return actionBreak
}

// scrapeWithRetry attempts to scrape a URL with up to maxRetries attempts.
func scrapeWithRetry(ctx context.Context, hooks PageHooks, url string, maxRetries int, page int) (string, error) {
	var html string
	err := pipe.Retry(ctx, pipe.Env{}, pipe.Policy{
		Attempts: maxRetries,
		Backoff:  func(attempt int) time.Duration { return time.Duration(1<<(attempt-1)) * time.Second },
		OnRetry: func(attempt int, delay time.Duration, err error) {
			slog.Warn("Pager: retry after scrape error", "page", page, logutil.LogKeyURL, url,
				"attempt", attempt, "delay", delay, logutil.LogKeyError, err)
		},
	}, func(_ context.Context, _ int) error {
		var err error
		html, err = hooks.RunScraper(url)
		return err
	})
	if err != nil {
		return "", err
	}
	return html, nil
}

// parseWithRetry attempts to parse the HTML with up to maxRetries attempts,
// re-scraping on parse failure.
func parseWithRetry(ctx context.Context, hooks PageHooks, url, html string, maxRetries int, page int) (any, error) {
	var err error
	var items any
	for attempt := range maxRetries {
		items, err = hooks.ParsePage(html)
		if err == nil {
			return items, nil
		}
		if attempt < maxRetries-1 {
			slog.Warn("Pager: retry after parse error", "page", page, logutil.LogKeyURL, url, "attempt", attempt+1, logutil.LogKeyError, err)
			reHTML, reErr := hooks.RunScraper(url)
			if reErr != nil {
				slog.Error("Pager: re-scrape failed after parse error", "page", page, logutil.LogKeyURL, url, logutil.LogKeyError, reErr)
				return nil, reErr
			}
			html = reHTML
		}
	}
	return items, err
}
