package browsers

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/KaraBala10/chatbang-pro/internal/config"
)

// Writes a made-up session cookie with a real browser, then imports it.
func TestLiveExtractChromium(t *testing.T) {
	exe := os.Getenv("CHATBANG_LIVE_BROWSER")
	if exe == "" {
		t.Skip("set CHATBANG_LIVE_BROWSER to a Chromium-based executable")
	}
	parent, err := snapshotParent(exe)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(parent, "chatbang-livetest-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(exe), chromedp.UserDataDir(dir),
		chromedp.Flag("password-store", false), chromedp.Flag("use-mock-keychain", false))
	alloc, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancel := chromedp.NewContext(alloc, chromedp.WithErrorf(quietErrorf))
	exp := cdp.TimeSinceEpoch(time.Now().Add(24 * time.Hour))
	err = chromedp.Run(ctx, network.SetCookie("__Secure-next-auth.session-token", "made-up").
		WithDomain("chatgpt.com").WithPath("/").WithSecure(true).WithExpires(&exp))
	config.CloseBrowser(ctx, cancel, allocCancel, dir)

	if err != nil {
		t.Fatal(err)
	}

	cookies, err := Extract(Source{Name: "Test", ProfileDir: "Default", ExecPath: exe, UserDataDir: dir, Kind: KindChromium})
	if err != nil {
		t.Fatal(err)
	}
	if len(cookies) != 1 || cookies[0].Value != "made-up" {
		t.Fatalf("got %d cookies, value not decrypted", len(cookies))
	}
}
