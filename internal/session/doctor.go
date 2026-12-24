package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/KaraBala10/chatbang-pro/internal/chaturl"
	"github.com/KaraBala10/chatbang-pro/internal/config"
)

// report prints the result of each check as it is known.
type report struct {
	out    io.Writer
	failed int
	warned int
}

func (r *report) ok(name, detail string) { fmt.Fprintf(r.out, "✓ %-18s %s\n", name, detail) }

func (r *report) fail(name, problem, fix string) {
	r.failed++
	fmt.Fprintf(r.out, "✗ %-18s %s\n", name, problem)
	if fix != "" {
		fmt.Fprintf(r.out, "  %-18s → %s\n", "", fix)
	}
}

// warn is for things chatbang-pro can do without.
func (r *report) warn(name, problem string) {
	r.warned++
	fmt.Fprintf(r.out, "! %-18s %s\n", name, problem)
}

const changedPage = "ChatGPT probably changed its page; check for a newer chatbang-pro release, or report this output"

type pageParts struct {
	Lang     string `json:"lang"`
	Layout   string `json:"layout"`
	Composer bool   `json:"composer"`
	Send     bool   `json:"send"`
	Title    string `json:"title"`
	URL      string `json:"url"`
}

func inspectPage(ctx context.Context) (pageParts, error) {
	js := `(() => {
		` + jsComposer + `
		return {
			lang: document.documentElement.lang || "?",
			layout: document.querySelector("form[data-chatgpt-composer]") ? "new" : "old",
			composer: !!` + jsComposerEl + `,
			send: isSendableControl(composerButton()),
			title: document.title,
			url: location.origin + location.pathname,
		};
	})()`
	var p pageParts
	return p, chromedp.Run(ctx, chromedp.Evaluate(js, &p))
}

// Doctor checks everything a reply depends on, up to sending one short message
// in a temporary chat, and reports whether all of it works.
func Doctor(out io.Writer, browser, profileDir, imagesDir, filesDir string, headless bool) bool {
	r := &report{out: out}
	if r.checkInstall(browser, profileDir, filesDir) {
		r.checkChat(browser, profileDir, imagesDir, filesDir, headless)
	}
	fmt.Fprintln(out)
	switch {
	case r.failed > 0:
		fmt.Fprintf(out, "%d problem(s) found.\n", r.failed)
	case r.warned > 0:
		fmt.Fprintf(out, "Working, with %d thing(s) to note.\n", r.warned)
	default:
		fmt.Fprintln(out, "Everything works.")
	}
	return r.failed == 0
}

func (r *report) checkInstall(browser, profileDir, filesDir string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	version, err := exec.CommandContext(ctx, browser, "--version").Output()
	if err != nil {
		r.fail("Browser", fmt.Sprintf("%s does not start: %v", browser, err), "reinstall it, or set browser= in the config file")
		return false
	}
	kind := ""
	if config.IsSnapBrowser(browser) {
		kind = ", Snap"
	}
	r.ok("Browser", fmt.Sprintf("%s (%s%s)", strings.TrimSpace(string(version)), browser, kind))

	if st, err := os.Stat(filepath.Join(profileDir, "Default")); err != nil || !st.IsDir() {
		r.fail("Profile", profileDir+" is not set up", "run chatbang-pro --config")
		return false
	}
	r.ok("Profile", profileDir)

	dir := filepath.Dir(filesDir)
	probe, err := os.CreateTemp(dir, ".doctor-*")
	if err != nil {
		r.fail("Downloads folder", fmt.Sprintf("cannot write to %s: %v", dir, err), "check its permissions and free space")
		return true
	}
	probe.Close()
	_ = os.Remove(probe.Name())
	r.ok("Downloads folder", dir)
	return true
}

func (r *report) checkChat(browser, profileDir, imagesDir, filesDir string, headless bool) {
	start := time.Now()
	s, err := newSession(browser, profileDir, imagesDir, filesDir, headless, chaturl.TempURL)
	if err != nil {
		if s != nil {
			r.explainOpen(s, err)
			s.Close()
		} else {
			r.fail("ChatGPT page", err.Error(), "close other browsers that use this profile and try again")
		}
		return
	}
	defer s.Close()
	page, err := inspectPage(s.ctx)
	if err != nil {
		r.fail("ChatGPT page", err.Error(), "try again")
		return
	}
	r.ok("ChatGPT page", fmt.Sprintf("opened in %.1fs (%s layout, language %s)", time.Since(start).Seconds(), page.Layout, page.Lang))
	if s.loggedIn() {
		r.ok("Login", "active")
	} else {
		r.warn("Login", "not logged in; some features need it (chatbang-pro --config)")
	}
	r.ok("Message box", "found")
	if _, err := findFileInput(s.ctx); err != nil {
		r.warn("Attachments", "no file input on the page; --file will not work")
	} else {
		r.ok("Attachments", "file input found")
	}

	const prompt = "Reply with exactly: *doctor* `ok`"
	if err := fillPrompt(s.ctx, prompt); err != nil {
		r.fail("Typing", err.Error(), changedPage)
		return
	}
	_ = waitForSendButton(s.ctx, 3*time.Second)
	if page, _ = inspectPage(s.ctx); !page.Send {
		r.fail("Send button", "not found or switched off with a message typed in", changedPage)
		return
	}
	r.ok("Send button", "found")

	r.checkReply(s, prompt)
}

func (r *report) checkReply(s *Session, prompt string) {
	var first atomic.Int64 // when the first text arrived
	s.capture.setOnText(func(string, string, bool) {
		first.CompareAndSwap(0, time.Now().UnixNano())
	})
	sent := time.Now()
	stop := make(chan struct{})
	timer := time.AfterFunc(90*time.Second, func() { close(stop) })
	defer timer.Stop()
	baseline, _ := evaluateResponseStatus(s.ctx)
	turn, _, err := s.submitAndCapture(prompt, nil, baseline, stop)
	switch {
	case err != nil:
		r.fail("Reply", err.Error(), "")
		return
	case interrupted(stop):
		r.fail("Reply", "none within 90 seconds", "open ChatGPT in a browser to see whether it answers there; otherwise: "+changedPage)
		return
	case turn.Text == "":
		status, _ := evaluateResponseStatus(s.ctx)
		if status.Error != "" {
			r.fail("Reply", "ChatGPT says: "+status.Error, "try again in a few minutes")
			return
		}
		r.fail("Reply", "sent, but the answer could not be read", changedPage)
		return
	}
	r.ok("Reply", fmt.Sprintf("complete after %.1fs", time.Since(sent).Seconds()))
	if turn.exact && first.Load() != 0 {
		r.ok("Live text", fmt.Sprintf("started after %.1fs", time.Unix(0, first.Load()).Sub(sent).Seconds()))
	} else {
		r.warn("Live text", "not available; replies appear only when complete")
	}
	if text, err := fetchFullResponse(s.ctx); err != nil || strings.TrimSpace(text) == "" {
		r.warn("Reply on page", "not found; Ctrl+C will not show the partial reply")
	} else {
		r.ok("Reply on page", "found")
	}
	if copyAssistantReply(s.ctx) == "" {
		r.warn("Copy button", "not found; only used when the live text is missing")
	} else {
		r.ok("Copy button", "found")
	}
}

// explainOpen says why the chat page did not get ready.
func (r *report) explainOpen(s *Session, err error) {
	page, pageErr := inspectPage(s.ctx)
	switch {
	case errors.Is(err, ErrLoginRequired):
		r.fail("Login", "expired or missing", "run chatbang-pro --config")
	case strings.Contains(err.Error(), "net::"):
		r.fail("Connection", err.Error(), "check the internet connection, VPN, or proxy")
	case pageErr != nil:
		r.fail("ChatGPT page", err.Error(), "try again; if it repeats, reinstall the browser")
	case strings.Contains(page.Title, "Just a moment"):
		r.fail("ChatGPT page", "Cloudflare asks to confirm you are human", "run chatbang-pro --no-headless and confirm it in the window")
	case !page.Composer && s.loggedIn():
		r.fail("Message box", "logged in, but the message box was not found on "+page.URL, changedPage)
	default:
		r.fail("ChatGPT page", fmt.Sprintf("%v (%s, title %q)", err, page.URL, page.Title), "try chatbang-pro --no-headless to see the page")
	}
}
