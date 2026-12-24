package config

import (
	"context"
	"time"

	"github.com/chromedp/chromedp"
)

const (
	closeGracefulTimeout = 5 * time.Second
	closeCancelTimeout   = 2 * time.Second
)

// CloseBrowser shuts down a chromedp browser without ever blocking for long.
//
// The chromedp cancel functions wait for the browser process to exit, but Snap
// Chromium refuses their kill signal, so calling them first hangs forever. Ask
// the browser to quit instead (this also lets it save its cookies), stop
// whatever is left of the profile, and only then cancel.
func CloseBrowser(ctx context.Context, tabCancel, allocCancel context.CancelFunc, profileDir string) {
	if ctx != nil && ctx.Err() == nil {
		runBounded(closeGracefulTimeout, func() { _ = chromedp.Cancel(ctx) })
	}
	ReleaseProfile(profileDir)
	runBounded(closeCancelTimeout, func() {
		if tabCancel != nil {
			tabCancel()
		}
		if allocCancel != nil {
			allocCancel()
		}
	})
}

// runBounded waits for fn, but no longer than timeout.
func runBounded(timeout time.Duration, fn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}
