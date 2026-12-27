package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/KaraBala10/chatbang-pro/internal/chaturl"
)

func isOnCustomGPTPathJS(gptPrefix string) (string, error) {
	prefixJSON, err := json.Marshal(gptPrefix)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`(() => {
		const expected = %s;
		if (!expected) return true;
		const p = location.pathname.replace(/\/$/, '');
		if (!p || p === '/') return false;
		return p === expected || p.startsWith(expected + '/');
	})()`, prefixJSON), nil
}

func isOnCustomGPTPath(ctx context.Context, gptPrefix string) (bool, error) {
	if gptPrefix == "" {
		return true, nil
	}
	js, err := isOnCustomGPTPathJS(gptPrefix)
	if err != nil {
		return false, err
	}
	var ok bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(js, &ok)); err != nil {
		return false, err
	}
	return ok, nil
}

func ensureCustomGPTPage(ctx context.Context, chatURL, gptPrefix string) error {
	if gptPrefix == "" {
		return nil
	}
	ok, err := isOnCustomGPTPath(ctx, gptPrefix)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}

	fmt.Fprintln(os.Stderr, "ChatGPT left the custom GPT — reopening…")
	if err := chromedp.Run(ctx, goTo(chatURL)); err != nil {
		return err
	}
	if err := chromedp.Run(ctx, chromedp.Sleep(500*time.Millisecond)); err != nil {
		return err
	}
	if err := tryActivateCustomGPT(ctx, gptPrefix); err != nil {
		return err
	}
	ok, err = isOnCustomGPTPath(ctx, gptPrefix)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return fmt.Errorf("could not return to custom GPT page %q", gptPrefix)
}

func customGPTActivateJS(gptPrefix string) (string, error) {
	prefixJSON, err := json.Marshal(gptPrefix)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`(() => {
		const expected = %s;
		const p = location.pathname.replace(/\/$/, '');
		if (!p || p === '/') return false;
		if (p !== expected && !p.startsWith(expected + '/')) return false;
		if (`+jsComposerEl+`) return true;
		if (p !== expected) return false;

		const buttons = document.querySelectorAll('button, a[role="button"]');
		for (const el of buttons) {
			const t = (el.textContent || '').trim().toLowerCase();
			if (t === 'start chat' || t.includes('start chat')) {
				el.click();
				return false;
			}
		}
		for (const el of document.querySelectorAll('a[href]')) {
			const href = el.getAttribute('href') || '';
			if (href.includes(expected) && href.includes('/c/')) {
				el.click();
				return false;
			}
		}
		return false;
	})()`, prefixJSON), nil
}

func tryActivateCustomGPT(ctx context.Context, gptPrefix string) error {
	clickJS, err := customGPTActivateJS(gptPrefix)
	if err != nil {
		return err
	}
	var done bool
	return chromedp.Run(ctx, chromedp.Evaluate(clickJS, &done))
}

// ErrLoginRequired means the browser profile has no active ChatGPT login.
var ErrLoginRequired = errors.New("ChatGPT is not logged in (the saved session is missing or expired); run chatbang-pro --config to log in again")

// loginRequired reports whether nobody is logged in. The message box says
// nothing about it: ChatGPT shows one to guests too, but does not let them use
// everything. It is false while the answer is unknown.
func loginRequired(ctx context.Context) bool {
	const js = `(async () => {
		if (location.hostname === 'auth.openai.com' || /^\/auth\/(login|error)/.test(location.pathname)) return true;
		if (document.readyState !== 'complete') return false;
		try {
			const r = await fetch('/api/auth/session', { credentials: 'include', signal: AbortSignal.timeout(5000) });
			if (!r.ok || !(r.headers.get('content-type') || '').includes('json')) return false;
			const d = await r.json();
			return !(d && (d.accessToken || d.user));
		} catch (e) { return false; }
	})()`
	var out bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(js, &out, awaitPromise)); err != nil {
		return false
	}
	return out
}

// loggedIn asks ChatGPT whether the profile has an active login.
func (s *Session) loggedIn() bool { return signedIn(s.ctx) }

func signedIn(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	const js = `fetch('/api/auth/session', { credentials: 'include', signal: AbortSignal.timeout(8000) })
		.then((r) => r.json()).then((d) => !!(d && d.accessToken)).catch(() => false)`
	var ok bool
	return chromedp.Run(ctx, chromedp.Evaluate(js, &ok, awaitPromise)) == nil && ok
}

// waitForLoad gives the page a moment to finish loading, so that its buttons
// respond, but does not insist: one stuck picture would hold it up forever.
func waitForLoad(ctx context.Context) {
	deadline := time.Now().Add(loadGrace)
	for time.Now().Before(deadline) {
		var state string
		if err := chromedp.Run(ctx, chromedp.Evaluate(`document.readyState`, &state)); err != nil || state == "complete" {
			return
		}
		time.Sleep(pollIntervalDone)
	}
}

// loggedOut asks twice, so that one odd answer does not end a session.
func loggedOut(ctx context.Context) bool {
	if !loginRequired(ctx) {
		return false
	}
	time.Sleep(time.Second)
	return loginRequired(ctx)
}

func waitForChatReady(ctx context.Context, chatURL string) error {
	gptPrefix := chaturl.CustomGPTPathPrefix(chatURL)

	pathCheckJS, err := isOnCustomGPTPathJS(gptPrefix)
	if err != nil {
		return err
	}
	readyJS := fmt.Sprintf(`(() => {
		if (document.title.includes('Just a moment')) return false;
		if (!`+jsComposerEl+`) return false;
		return %s;
	})()`, pathCheckJS)

	deadline := time.Now().Add(navTimeout)
	nextNotice := time.Now().Add(8 * time.Second)
	notifiedDialog := false
	nextLoginCheck := time.Now().Add(loginCheckDelay)
	loginMisses := 0
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if gptPrefix != "" {
			if err := ensureCustomGPTPage(ctx, chatURL, gptPrefix); err != nil {
				if loginRequired(ctx) {
					return ErrLoginRequired
				}
				return err
			}
		}
		if dismissBlockingDialogs(ctx) && !notifiedDialog {
			fmt.Fprintln(os.Stderr, "Dismissed ChatGPT's Too many requests dialog.")
			notifiedDialog = true
		}
		var ready bool
		err := chromedp.Run(ctx,
			chromedp.Evaluate(readyJS, &ready),
		)
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			// The page is navigating (login redirect, custom GPT); look again.
			time.Sleep(pollIntervalDone)
			continue
		}
		if ready {
			waitForLoad(ctx)
			if loggedOut(ctx) {
				return ErrLoginRequired
			}
			return chromedp.Run(ctx, chromedp.Sleep(500*time.Millisecond))
		}
		if time.Now().After(nextLoginCheck) {
			// Ask twice so a page that is still loading is not mistaken for a logout.
			if loginRequired(ctx) {
				if loginMisses++; loginMisses >= 2 {
					return ErrLoginRequired
				}
			} else {
				loginMisses = 0
			}
			nextLoginCheck = time.Now().Add(loginCheckInterval)
		}
		if gptPrefix != "" {
			if err := tryActivateCustomGPT(ctx, gptPrefix); err != nil {
				return err
			}
		}
		if time.Now().After(nextNotice) {
			fmt.Fprintln(os.Stderr, "Still waiting for chat to start…")
			nextNotice = time.Now().Add(10 * time.Second)
		}
		time.Sleep(pollIntervalDone)
	}
	return fmt.Errorf("chatgpt.com did not become ready within %s", navTimeout)
}
