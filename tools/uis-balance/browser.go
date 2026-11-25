package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/chromedp/chromedp"
)

func readBalance(s settings) (minor int64, resultErr error) {
	lifetime, cancelLifetime := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancelLifetime()
	alloc, stop := chromedp.NewExecAllocator(lifetime,
		chromedp.ExecPath(s.browser),
		chromedp.UserDataDir(s.userDataDir),
		chromedp.Flag("profile-directory", s.profileDir),
		chromedp.Flag("remote-debugging-address", "127.0.0.1"),
		chromedp.Flag("no-first-run", true),
		chromedp.Flag("no-default-browser-check", true),
		chromedp.Flag("headless", "new"),
		chromedp.Flag("no-sandbox", false),
		chromedp.WSURLReadTimeout(12*time.Second),
	)
	defer stop()
	// CDP errors can contain URLs or page data. Only report fixed error codes.
	browser, cancel := chromedp.NewContext(alloc, chromedp.WithErrorf(func(string, ...any) {}))
	defer cancel()
	if err := chromedp.Run(browser); err != nil {
		return 0, errors.New("browser_start_failed")
	}
	defer func() {
		closeCtx, cancelClose := context.WithTimeout(browser, 5*time.Second)
		defer cancelClose()
		if err := chromedp.Cancel(closeCtx); resultErr == nil &&
			(err != nil || errors.Is(closeCtx.Err(), context.DeadlineExceeded)) {
			minor, resultErr = 0, errors.New("browser_shutdown_failed")
		}
	}()

	ctx, cancelRead := context.WithTimeout(browser, 25*time.Second)
	defer cancelRead()
	if s.accountURL != "" {
		accountPage := s
		accountPage.cardSelector, accountPage.rowSelector = "", ""
		if _, err := awaitPage(ctx, s.accountURL, accountPage, verifyAccount); err != nil {
			return 0, err
		}
		s.accountSelector = ""
		s.accountLabel = ""
	}
	return awaitPage(ctx, s.financeURL, s, snapshot.balance)
}

func verifyAccount(page snapshot) (int64, error) {
	switch {
	case page.Login:
		return 0, errSession
	case !page.FinancePage || !page.AccountMatches:
		return 0, errAccount
	default:
		return 0, nil
	}
}

func awaitPage(ctx context.Context, target string, s settings, read func(snapshot) (int64, error)) (int64, error) {
	if err := chromedp.Run(ctx, chromedp.Navigate(target)); err != nil {
		return 0, errors.New("navigation_failed")
	}
	args, err := json.Marshal([6]string{
		target, s.expectedAccount, s.accountSelector, s.accountLabel, s.cardSelector, s.rowSelector,
	})
	if err != nil {
		return 0, errors.New("invalid_configuration")
	}
	expression := "(" + inspectFinancePage + ")(..." + string(args) + ")"
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	_, lastErr := read(snapshot{})
	for {
		var current snapshot
		if err := chromedp.Run(ctx, chromedp.Evaluate(expression, &current)); err == nil {
			value, err := read(current)
			if err == nil || errors.Is(err, errSession) {
				return value, err
			}
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return 0, lastErr
		case <-ticker.C:
		}
	}
}

const inspectFinancePage = `(expectedURL, expectedAccount, accountSelector, accountLabel, cardSelector, rowSelector) => {
	const target = new URL(expectedURL);
	const visible = (element) => element.getClientRects().length > 0 &&
		getComputedStyle(element).visibility === "visible";
	const visibleMatches = (root, selector) => [...root.querySelectorAll(selector)].filter(visible);
	const text = (element) => (element instanceof HTMLInputElement ? element.value : element.innerText)
		.trim().replace(/\s+/gu, " ");
	const page = {
		login: location.origin === "https://sso.uiscom.ru" ||
			(location.origin === target.origin &&
				visibleMatches(document, 'input[type="password"]').length > 0),
		financePage: location.origin === target.origin && location.pathname === target.pathname &&
			location.hash === target.hash,
		accountMatches: false,
		row: "",
	};
	if (page.login || !page.financePage) return page;
	let accounts = accountSelector ? visibleMatches(document, accountSelector) : [];
	if (accountLabel) {
		accounts = accounts.filter((e) => text(e) === accountLabel).map((e) => e.nextElementSibling)
			.filter((e) => e && visible(e));
	}
	page.accountMatches = !accountSelector || (accounts.length === 1 && text(accounts[0]) === expectedAccount);
	if (!page.accountMatches || !cardSelector) return page;
	// The configured selector identifies the top finance card in document order.
	const [card] = visibleMatches(document, cardSelector);
	if (!card) return page;
	const rows = visibleMatches(card, rowSelector);
	if (rows.length === 1) page.row = rows[0].innerText;
	return page;
}`
