package session

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/KaraBala10/chatbang-pro/internal/config"
)

func TestVisibleTextKeepsOrdinaryReplies(t *testing.T) {
	for _, in := range []string{
		"Thinking about it, yes.",
		"Thinking, Fast and Slow is a book.",
		"Two causes:\n\n- could not create the file\n- it’s read-only",
	} {
		if got := visibleAssistantText(in); got != in {
			t.Fatalf("got %q want %q", got, in)
		}
	}
	for _, in := range []string{"ThinkingHello", "Thinking...\nHello", "Thinking\nHello"} {
		if got := visibleAssistantText(in); got != "Hello" {
			t.Fatalf("%q: got %q", in, got)
		}
	}
}

func TestFileIDFromSediment(t *testing.T) {
	if got := fileIDFromPointer("sediment://file_00ab12"); got != "file_00ab12" {
		t.Fatalf("got %q", got)
	}
}

// Page scripts live in Go raw strings, where a doubled backslash reaches the
// regex as a literal one and silently breaks it.
func TestPageScriptsHaveNoDoubledEscapes(t *testing.T) {
	for _, name := range []string{"constants.go", "files.go", "images.go", "gpt.go"} {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{`\\s`, `\\*`, `\\d`} {
			if strings.Contains(string(src), bad) {
				t.Errorf("%s contains %s", name, bad)
			}
		}
	}
}

// Runs the page scripts in a real browser against a local stand-in page.
func TestLivePageScripts(t *testing.T) {
	exe := os.Getenv("CHATBANG_LIVE_BROWSER")
	if exe == "" {
		t.Skip("set CHATBANG_LIVE_BROWSER to a Chromium-based executable")
	}
	png := strings.Repeat("\x89PNG\r\n\x1a\n", 1500)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("/backend-api/files/file_1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"download_url":"/img.png"}`))
	})
	mux.HandleFunc("/img.png", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(png)) })
	mux.HandleFunc("/backend-api/conversation/c1/interpreter/download", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("message_id") != "m1" || r.URL.Query().Get("sandbox_path") != "/mnt/data/list.txt" {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"download_url":"/list.txt"}`))
	})
	mux.HandleFunc("/list.txt", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("1\n2\n")) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<body><section data-testid="conversation-turn-2" data-turn="assistant"><h6>ChatGPT said:</h6>
			<div class="markdown"><p>alpha</p><ul><li>beta</li></ul></div>
			<a href="/backend-api/conversation/c1/interpreter/download?message_id=m1&amp;sandbox_path=%2Fmnt%2Fdata%2Flist.txt">get</a>
			<button data-testid="copy-turn-action-button">x</button></section></body>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(exe), chromedp.UserDataDir(dir))
	alloc, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	root, cancel := chromedp.NewContext(alloc, chromedp.WithErrorf(suppressChromedpNoise))
	defer config.CloseBrowser(root, cancel, allocCancel, dir)
	ctx, timeout := context.WithTimeout(root, 40*time.Second)
	defer timeout()
	if err := chromedp.Run(ctx, chromedp.Navigate(srv.URL)); err != nil {
		t.Fatal(err)
	}

	if !loginRequired(ctx) {
		t.Error("logged-out page was not detected")
	}
	text, err := fetchFullResponse(ctx)
	if err != nil || !strings.Contains(text, "alpha\n") || !strings.Contains(text, "beta") || strings.Contains(text, "said") {
		t.Errorf("text = %q err=%v", text, err)
	}
	if got := fetchFileDownloadURL(ctx, "file_1"); got != srv.URL+"/img.png" {
		t.Errorf("download url = %q", got)
	}
	if got := fetchURLViaPage(ctx, srv.URL+"/img.png"); string(got) != png {
		t.Errorf("image bytes = %d, want %d", len(got), len(png))
	}
	b, name, err := downloadSandboxAPI(ctx, "c1", "m1", "/mnt/data/list.txt")
	if err != nil || string(b) != "1\n2\n" || name != "list.txt" {
		t.Errorf("sandbox file = %q %q %v", b, name, err)
	}
	refs := scrapeAssistantFileRefs(ctx)
	for _, u := range refs.DownloadURLs {
		if !strings.Contains(u, "sandbox_path=") {
			t.Errorf("truncated download url %q", u)
		}
	}
	if len(refs.DownloadURLs) == 0 {
		t.Error("no download url found")
	}
}

// The layout ChatGPT switched to in late 2026: no data-testid on turns, one
// element per exchange, ads with pictures, and an all-purpose composer button.
// The labels are in no language at all: nothing may depend on them.
func TestLiveKeyedLayout(t *testing.T) {
	exe := os.Getenv("CHATBANG_LIVE_BROWSER")
	if exe == "" {
		t.Skip("set CHATBANG_LIVE_BROWSER to a Chromium-based executable")
	}
	composer := func(button string) string {
		return `<form data-chatgpt-composer><div contenteditable="true" role="textbox"></div>` + button + `</form>`
	}
	const (
		user  = `<h4 data-conversation-role="user">You said:</h4><div data-user-message-bubble>image of our content policy</div><div data-chatgpt-search-unit-key="t:0:user"><div data-markdown-copy="exclude"><button aria-label="qopy mine"><svg><path d="M1 1"/></svg></button><button aria-label="qedit"><svg><path d="M2 2"/></svg></button></div></div>`
		ad    = `<div><img src="data:image/webp;base64,UklGRg=="></div>`
		voice = `<button type="button" data-composer-primary-action data-composer-voice-start aria-label="qvoice">v</button>`
		stop  = `<button type="button" data-composer-primary-action aria-label="qstop">s</button>`
	)
	turn := func(key, body string) string {
		return `<div data-turn-key="` + key + `">` + user + body + ad + `</div>`
	}
	answer := `<div data-turn-activity-window><h4>ChatGPT said:</h4><div data-response-body="m1"><p>alpha</p><p>beta</p>
		<span><button aria-label="qopen my list.txt"></button><span>my list.txt</span><span><button aria-label="qget"></button></span></span></div></div><div data-markdown-copy="exclude"><button aria-haspopup="menu" aria-label="qmenu"></button><button aria-label="qopy" onclick="navigator.clipboard.writeText('copied **text**')"><svg><path d="M1 1"/></svg></button><button aria-label="qagain"><svg><path d="M3 3"/></svg></button></div>`
	picture := `<div data-response-body="m2"><div data-testid="generated-image-gallery"><button aria-label="qedit 1"></button></div></div><div data-markdown-copy="exclude"><button aria-label="qretry" onclick="document.title='clicked'"><svg><path d="M3 3"/></svg></button></div>`
	pages := map[string]string{
		"/busy":    turn("t1", `<div data-turn-activity-window>ChatGPT is responding</div>`) + composer(stop),
		"/writing": turn("t1", `<div data-turn-activity-window><div data-chatgpt-assistant-response><h4>ChatGPT said:</h4><p>half an</p></div></div>`) + composer(stop),
		"/text":    turn("t1", answer) + composer(voice),
		"/image":   turn("t2", picture) + composer(voice),
		"/error":   turn("t3", `<aside role="alert"><div>No response from ChatGPT.</div><button>Retry</button></aside>`) + composer(voice),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<!DOCTYPE html><meta charset=utf-8><body>" + pages[r.URL.Path]))
	}))
	defer srv.Close()

	dir := t.TempDir()
	alloc, allocCancel := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(exe), chromedp.UserDataDir(dir))...)
	root, cancel := chromedp.NewContext(alloc, chromedp.WithErrorf(suppressChromedpNoise))
	defer config.CloseBrowser(root, cancel, allocCancel, dir)
	ctx, timeout := context.WithTimeout(root, 40*time.Second)
	defer timeout()
	open := func(path string) responseStatus {
		t.Helper()
		if err := chromedp.Run(ctx, chromedp.Navigate(srv.URL+path)); err != nil {
			t.Fatal(err)
		}
		st, err := evaluateResponseStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	// A picture that never loads must not keep the page from being used.
	hang := make(chan struct{})
	stuck := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/never.png" {
			<-hang
			return
		}
		_, _ = w.Write([]byte(`<body><img src="/never.png">` + composer(voice)))
	}))
	defer stuck.Close()
	defer close(hang)
	begun := time.Now()
	if err := chromedp.Run(ctx, goTo(stuck.URL)); err != nil {
		t.Error(err)
	}
	if err := waitForChatReady(ctx, stuck.URL); err != nil || time.Since(begun) > loadGrace+4*time.Second {
		t.Errorf("page with a stuck picture: %v after %s", err, time.Since(begun))
	}

	if st := open("/busy"); !st.Generating || st.ImageGenerating || composerAcceptsPrompt(ctx) {
		t.Errorf("busy = %+v", st)
	}
	if st := open("/writing"); !st.Generating {
		t.Errorf("writing = %+v", st)
	}
	if got := grabStoppedText(ctx, ""); got != "half an" {
		t.Errorf("partial reply = %q", got)
	}
	st := open("/text")
	if st.Generating || !st.CopyReady || st.HasImage || st.ImageFailed || st.NodeCount != 1 || st.UserCount != 1 || !composerAcceptsPrompt(ctx) {
		t.Errorf("text = %+v", st)
	}
	if text, err := fetchFullResponse(ctx); err != nil || !strings.HasPrefix(text, "alpha\n") || strings.Contains(text, "said") {
		t.Errorf("reply = %q err=%v", text, err)
	}
	if got := copyAssistantReply(ctx); got != "copied **text**" {
		t.Errorf("copy = %q", got)
	}
	if refs := scrapeAssistantFileRefs(ctx); refs.MessageID != "m1" || len(refs.SandboxPaths) != 1 || refs.SandboxPaths[0] != "sandbox:/mnt/data/my list.txt" {
		t.Errorf("file refs = %+v", refs)
	}
	if st := open("/image"); st.Generating || !st.HasImage || st.LastImage != "turn:t2" {
		t.Errorf("image = %+v", st)
	}
	if got := copyAssistantReply(ctx); got != "" {
		t.Errorf("copied %q from a picture", got)
	}
	var title string
	if _ = chromedp.Run(ctx, chromedp.Title(&title)); title == "clicked" {
		t.Error("clicked a button that is not the copy button")
	}
	if urls := scrapeAssistantImageURLs(ctx); len(urls) != 0 {
		t.Errorf("ad picture taken for a reply: %q", urls)
	}
	if st := open("/error"); noAnswer(responseStatus{}, st) == nil || st.Error != "No response from ChatGPT." {
		t.Errorf("error = %+v", st)
	}
	if shown, err := setComposerText(ctx, "one\ntwo"); err != nil || !composerHasPrompt(shown, "one\ntwo") {
		t.Errorf("composer = %q err=%v", shown, err)
	}
}

func TestTemporaryChatIsNeverReopened(t *testing.T) {
	const id = "https://chatgpt.com/c/6b2d21cc-a5c0-83eb-a39b-772cf7394262"
	s := &Session{chatURL: "https://chatgpt.com/?temporary-chat=true", convURL: id}
	// Without a browser, going any further than the check would panic.
	if err := s.reloadConversation(); err == nil {
		t.Fatal("a temporary chat must not be reloaded as a regular one")
	}
	s.announceConversationURL()
	if s.shownChat {
		t.Fatal("link of a temporary chat was shown")
	}
}

func TestLiveGuestPage(t *testing.T) {
	exe := os.Getenv("CHATBANG_LIVE_BROWSER")
	if exe == "" {
		t.Skip("set CHATBANG_LIVE_BROWSER to a Chromium-based executable")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth/session" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`<body><div role="dialog" style="display:none">Too many requests<button>Got it</button></div>
			<form data-chatgpt-composer><div contenteditable="true" role="textbox"></div></form>`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	alloc, allocCancel := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(exe), chromedp.UserDataDir(dir))...)
	root, cancel := chromedp.NewContext(alloc, chromedp.WithErrorf(suppressChromedpNoise))
	defer config.CloseBrowser(root, cancel, allocCancel, dir)
	ctx, timeout := context.WithTimeout(root, 30*time.Second)
	defer timeout()
	if err := chromedp.Run(ctx, goTo(srv.URL)); err != nil {
		t.Fatal(err)
	}
	begun := time.Now()
	if dismissBlockingDialogs(ctx) || time.Since(begun) > time.Second {
		t.Errorf("a hidden dialog was clicked, after %s", time.Since(begun))
	}
	if err := waitForChatReady(ctx, srv.URL); !errors.Is(err, ErrLoginRequired) {
		t.Errorf("guest page: %v, want the login message", err)
	}
}

func TestLiveWaitForLogin(t *testing.T) {
	exe := os.Getenv("CHATBANG_LIVE_BROWSER")
	if exe == "" {
		t.Skip("set CHATBANG_LIVE_BROWSER to a Chromium-based executable")
	}
	var in atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth/session" && in.Load() {
			_, _ = w.Write([]byte(`{"accessToken":"made-up"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	alloc, allocCancel := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(exe), chromedp.UserDataDir(dir))...)
	ctx, cancel := chromedp.NewContext(alloc, chromedp.WithErrorf(suppressChromedpNoise))
	defer config.CloseBrowser(ctx, cancel, allocCancel, dir)
	if err := chromedp.Run(ctx, goTo(srv.URL)); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	pressed := make(chan struct{})
	close(pressed)
	if err := waitForLogin(ctx, &out, pressed, 0); err == nil || !strings.Contains(out.String(), "Log in to ChatGPT") {
		t.Fatalf("Enter should give up: %v, %q", err, out.String())
	}

	out.Reset()
	time.AfterFunc(2*time.Second, func() { in.Store(true) })
	noEnter := enterPressed(strings.NewReader("")) // no terminal
	if err := waitForLogin(ctx, &out, noEnter, time.Minute); err != nil || out.Len() != 0 {
		t.Fatalf("login not noticed: %v, %q", err, out.String())
	}

	in.Store(false)
	time.AfterFunc(time.Second, func() { config.ReleaseProfile(dir) }) // the window is closed
	if err := waitForLogin(ctx, &out, noEnter, time.Minute); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("closed window: %v", err)
	}
}
