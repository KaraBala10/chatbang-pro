package session

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"

	"github.com/KaraBala10/chatbang-pro/internal/browsers"
	"github.com/KaraBala10/chatbang-pro/internal/chaturl"
	"github.com/KaraBala10/chatbang-pro/internal/config"
)

// Setup imports a ChatGPT session from another browser, or falls back to manual login.
func Setup(browser, profileDir, homeDir string) error {
	sources := browsers.Discover(homeDir)
	fmt.Println("Chatbang Pro setup")
	fmt.Println()
	if len(sources) == 0 {
		fmt.Println("No other browser profiles found on this system.")
		fmt.Println()
		return LoginProfile(browser, profileDir)
	}

	fmt.Println("Import a ChatGPT session from another browser, or log in manually.")
	fmt.Println()
	src, err := browsers.PromptSelect(os.Stdout, os.Stdin, sources)
	if err != nil {
		return err
	}
	if src == nil {
		return LoginProfile(browser, profileDir)
	}

	fmt.Printf("Reading session from %s…\n", src.Label())
	cookies, err := browsers.Extract(*src)
	if err != nil {
		fmt.Printf("Could not import that session: %v\n", err)
		fmt.Println("Falling back to manual login.")
		fmt.Println()
		return LoginProfile(browser, profileDir)
	}

	fmt.Printf("Found a ChatGPT session (%d cookies). Opening it in %s…\n", len(cookies), browser)
	return importProfile(browser, profileDir, cookies)
}

func importProfile(browser, profileDir string, cookies []browsers.Cookie) error {
	return setUpProfile(browser, profileDir, cookies)
}

// LoginProfile opens a visible browser to log in by hand.
func LoginProfile(browser, profileDir string) error {
	return setUpProfile(browser, profileDir, nil)
}

// setUpProfile opens ChatGPT in a window, with an imported login if there is
// one, and saves the profile as soon as ChatGPT says somebody is logged in.
func setUpProfile(browser, profileDir string, cookies []browsers.Cookie) error {
	if err := config.PrepareProfile(profileDir); err != nil {
		return err
	}
	allocatorCtx, allocCancel := chromedp.NewExecAllocator(
		context.Background(),
		config.AllocatorOptions(browser, profileDir, false)...,
	)
	ctx, ctxCancel := chromedp.NewContext(allocatorCtx, chromedp.WithErrorf(suppressChromedpNoise))
	defer config.CloseBrowser(ctx, ctxCancel, allocCancel, profileDir)

	if err := chromedp.Run(ctx, chromedp.Navigate("about:blank")); err != nil {
		return fmt.Errorf("could not open the browser: %w", err)
	}
	if err := applyCookies(ctx, cookies); err != nil {
		return fmt.Errorf("could not apply the imported login: %w", err)
	}
	if err := chromedp.Run(ctx, goTo(chaturl.DefaultURL)); err != nil {
		return fmt.Errorf("could not open ChatGPT: %w", err)
	}

	quiet := time.Duration(0)
	if len(cookies) > 0 {
		quiet = importGrace // usually nothing is left to do for the user
	}
	err := waitForLogin(ctx, os.Stdout, enterPressed(os.Stdin), quiet)
	if err != nil {
		return err
	}
	fmt.Println("Logged in. Saving and closing the browser…")
	time.Sleep(cookieSettle)
	return nil
}

const (
	importGrace   = 12 * time.Second
	loginTimeout  = 15 * time.Minute
	loginInterval = 1500 * time.Millisecond
	cookieSettle  = 2 * time.Second
)

// enterPressed delivers a value when Enter is pressed. The end of the input is
// not a key: without a terminal there is just nobody to press it.
func enterPressed(r io.Reader) <-chan struct{} {
	pressed := make(chan struct{})
	go func() {
		if _, err := bufio.NewReader(r).ReadString('\n'); err == nil {
			close(pressed)
		}
	}()
	return pressed
}

// waitForLogin waits until ChatGPT says somebody is logged in. After quiet it
// tells the user what to do. It leaves the page alone, as the user may be typing.
func waitForLogin(ctx context.Context, out io.Writer, giveUp <-chan struct{}, quiet time.Duration) error {
	start := time.Now()
	asked := false
	for time.Since(start) < loginTimeout {
		if signedIn(ctx) {
			return nil
		}
		if ctx.Err() != nil {
			return errors.New("the browser window was closed before the login was finished; run chatbang-pro --config to try again")
		}
		if !asked && time.Since(start) >= quiet {
			asked = true
			if quiet > 0 {
				fmt.Fprintln(out, "\nThe copied login is not valid any more.")
			}
			fmt.Fprintln(out, "\nLog in to ChatGPT in the window that opened.")
			fmt.Fprintln(out, "This goes on by itself once you are logged in. Press Enter here to give up.")
		}
		select {
		case <-giveUp:
			return errors.New("not logged in; run chatbang-pro --config to try again")
		case <-ctx.Done():
		case <-time.After(loginInterval):
		}
	}
	return fmt.Errorf("nobody logged in within %s; run chatbang-pro --config to try again", loginTimeout)
}

func applyCookies(ctx context.Context, cookies []browsers.Cookie) error {
	params := make([]*network.CookieParam, 0, len(cookies))
	for _, c := range cookies {
		params = append(params, toCookieParam(c))
	}
	return chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return storage.SetCookies(params).Do(ctx)
	}))
}

func toCookieParam(c browsers.Cookie) *network.CookieParam {
	p := &network.CookieParam{
		Name:     c.Name,
		Value:    c.Value,
		Path:     c.Path,
		Secure:   c.Secure,
		HTTPOnly: c.HTTPOnly,
		SameSite: cookieSameSite(c.SameSite),
		URL:      cookieURL(c),
	}
	if p.Path == "" {
		p.Path = "/"
	}
	if strings.HasPrefix(c.Name, "__Host-") {
		p.Domain = ""
		p.Path = "/"
		p.Secure = true
	} else {
		p.Domain = c.Domain
	}
	if c.Expires > 0 && !c.Session {
		exp := cdp.TimeSinceEpoch(time.Unix(int64(c.Expires), 0))
		p.Expires = &exp
	}
	return p
}

func cookieURL(c browsers.Cookie) string {
	host := strings.TrimPrefix(c.Domain, ".")
	path := c.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	scheme := "http"
	if c.Secure || strings.HasPrefix(c.Name, "__Secure-") || strings.HasPrefix(c.Name, "__Host-") {
		scheme = "https"
	}
	return scheme + "://" + host + path
}

func cookieSameSite(v string) network.CookieSameSite {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "strict":
		return network.CookieSameSiteStrict
	case "lax":
		return network.CookieSameSiteLax
	case "none":
		return network.CookieSameSiteNone
	default:
		return ""
	}
}
