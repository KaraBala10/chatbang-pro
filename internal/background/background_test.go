package background

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fatih/color"
)

type fakeChat struct {
	mu          sync.Mutex
	opened      []string
	openErr     error
	closed      int
	killed      bool
	started     chan struct{}
	interrupted chan struct{}
	loading     chan struct{} // when set, Open waits for it
}

func (c *fakeChat) Open(url string) error {
	if c.loading != nil {
		<-c.loading
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.opened = append(c.opened, url)
	return c.openErr
}

func (c *fakeChat) RunTurn(prompt string, _ []string) error {
	switch prompt {
	case "fail":
		return errors.New("it broke")
	case "stuck": // ignores Interrupt, ends with the browser
		c.started <- struct{}{}
		for {
			c.mu.Lock()
			killed := c.killed
			c.mu.Unlock()
			if killed {
				return errors.New("closed")
			}
			time.Sleep(5 * time.Millisecond)
		}
	case "slow":
		c.started <- struct{}{}
		<-c.interrupted
		fmt.Print("partial")
		return nil
	}
	if prompt == "color?" {
		fmt.Print(!color.NoColor)
		return nil
	}
	fmt.Print("reply to " + prompt)
	return nil
}

func (c *fakeChat) Interrupt() { c.interrupted <- struct{}{} }
func (c *fakeChat) Kill() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.killed = true
}

func (c *fakeChat) Alive() bool { return true }
func (c *fakeChat) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed++
}

type harness struct {
	t     *testing.T
	dir   string
	chat  *fakeChat
	made  int
	ended chan error
}

func start(t *testing.T, idle time.Duration) *harness {
	return startServer(t, idle, 0)
}

func startServer(t *testing.T, idle, grace time.Duration) *harness {
	h := &harness{t: t, dir: t.TempDir(), ended: make(chan error, 1),
		chat: &fakeChat{started: make(chan struct{}, 1), interrupted: make(chan struct{}, 4)}}
	srv := &Server{StateDir: h.dir, Build: "b1", Idle: idle, grace: grace, NewChat: func(string) (Chat, error) {
		h.made++
		return h.chat, nil
	}}
	go func() { h.ended <- srv.Run(nil) }()
	for range 200 {
		if _, err := os.Stat(socketPath(h.dir)); err == nil {
			return h
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("server did not start")
	return nil
}

// ask runs one command and returns the server's answer and what it printed.
func (h *harness) ask(req request) (answer, stdout, stderr string) {
	h.t.Helper()
	conn, err := dial(h.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	defer conn.Close()
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	answer, err = exchange(conn, req, outW, errW)
	outW.Close()
	errW.Close()
	if err != nil {
		h.t.Fatal(err)
	}
	out, _ := io.ReadAll(outR)
	errs, _ := io.ReadAll(errR)
	return answer, string(out), string(errs)
}

func (h *harness) waitEnd() {
	h.t.Helper()
	select {
	case err := <-h.ended:
		if err != nil {
			h.t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		h.t.Fatal("server did not end")
	}
	if _, err := os.Stat(socketPath(h.dir)); !os.IsNotExist(err) {
		h.t.Fatal("socket left behind")
	}
}

func turnOf(url, msg string) request {
	return request{Kind: kindTurn, Build: "b1", ChatURL: url, Message: msg}
}

func TestTurnsShareOneBrowser(t *testing.T) {
	h := start(t, time.Minute)
	for _, msg := range []string{"one", "two"} {
		if a, out, _ := h.ask(turnOf("u1", msg)); a != "0" || out != "reply to "+msg {
			t.Fatalf("%s: answer %q stdout %q", msg, a, out)
		}
	}
	if a, _, _ := h.ask(turnOf("u2", "three")); a != "0" {
		t.Fatalf("answer %q", a)
	}
	if a, _, errs := h.ask(turnOf("u2", "fail")); a != "1" || !strings.Contains(errs, "it broke") {
		t.Fatalf("answer %q stderr %q", a, errs)
	}
	if stopped, err := Stop(h.dir); !stopped || err != nil {
		t.Fatalf("stop: %v %v", stopped, err)
	}
	h.waitEnd()
	if h.made != 1 || h.chat.closed != 1 {
		t.Fatalf("browsers started %d, closed %d", h.made, h.chat.closed)
	}
	// Each reply loads the next chat; only the switch to u2 costs an extra load.
	if got := strings.Join(h.chat.opened, " "); got != "u1 u1 u2 u2" {
		t.Fatalf("opened %q", got)
	}
}

func TestColorFollowsTheCommand(t *testing.T) {
	h := start(t, time.Minute)
	for _, plain := range []bool{true, false} {
		req := turnOf("u", "color?")
		req.NoColor = plain
		if _, out, _ := h.ask(req); out != fmt.Sprint(!plain) {
			t.Fatalf("NoColor=%v: colors %s", plain, out)
		}
	}
	_, _ = Stop(h.dir)
	h.waitEnd()
}

func TestBusyAndInterrupt(t *testing.T) {
	h := start(t, time.Minute)
	conn, err := dial(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, _ := os.Pipe()
	answer := make(chan string, 1)
	go func() {
		a, _ := exchange(conn, turnOf("u", "slow"), outW, outW)
		answer <- a
	}()
	<-h.chat.started
	if a, _, _ := h.ask(turnOf("u", "x")); a != answerBusy {
		t.Fatalf("answer %q, want busy", a)
	}
	if _, err := Stop(h.dir); err == nil {
		t.Fatal("a busy server must not be stopped")
	}
	_, _ = conn.Write([]byte(stopLine))
	if a := <-answer; a != "0" {
		t.Fatalf("answer %q", a)
	}
	outW.Close()
	if out, _ := io.ReadAll(outR); !strings.HasSuffix(string(out), "partial") {
		t.Fatalf("stdout %q", out)
	}
	_, _ = Stop(h.dir)
	h.waitEnd()
}

// A command that arrives while the next page loads waits for it, and a further
// one must see the server as busy the whole time.
func TestClaimWhilePageLoads(t *testing.T) {
	h := start(t, time.Minute)
	h.chat.loading = make(chan struct{})
	h.ask(turnOf("u", "one")) // the page for the next chat is now loading
	conn, err := dial(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	null, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	answer := make(chan string, 1)
	go func() {
		a, _ := exchange(conn, turnOf("u", "slow"), null, null)
		answer <- a
	}()
	time.Sleep(100 * time.Millisecond)
	if a, _, _ := h.ask(turnOf("u", "x")); a != answerBusy {
		t.Fatalf("while loading: %q, want busy", a)
	}
	h.chat.loading <- struct{}{}
	<-h.chat.started
	if a, _, _ := h.ask(turnOf("u", "x")); a != answerBusy {
		t.Fatalf("while answering: %q, want busy", a)
	}
	close(h.chat.loading)
	_, _ = conn.Write([]byte(stopLine))
	if a := <-answer; a != "0" {
		t.Fatalf("answer %q", a)
	}
	_, _ = Stop(h.dir)
	h.waitEnd()
}

func TestPageThatDoesNotLoadIsNotKept(t *testing.T) {
	h := start(t, time.Minute)
	h.chat.openErr = errors.New("timed out")
	for range 2 { // the second command must get a new browser, not the broken page
		if a, out, _ := h.ask(turnOf("u", "one")); a != "0" || out != "reply to one" {
			t.Fatalf("answer %q stdout %q", a, out)
		}
	}
	_, _ = Stop(h.dir)
	h.waitEnd()
	if h.made != 2 || h.chat.closed != 2 {
		t.Fatalf("browsers started %d, closed %d", h.made, h.chat.closed)
	}
}

func TestKilledCommandStopsReply(t *testing.T) {
	h := start(t, time.Minute)
	conn, err := dial(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = exchange(conn, turnOf("u", "slow"), os.Stdout, os.Stderr) }()
	<-h.chat.started
	_ = conn.CloseWrite()
	if a, _, _ := h.ask(request{Kind: kindTurn, Build: "b1", ChatURL: "u", Message: "x"}); a != "0" && a != answerBusy {
		t.Fatalf("answer %q", a)
	}
	for range 100 {
		if stopped, _ := Stop(h.dir); stopped {
			h.waitEnd()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("reply kept running")
}

func TestStuckPageIsClosed(t *testing.T) {
	h := startServer(t, time.Minute, 100*time.Millisecond)
	conn, err := dial(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	null, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	go func() { _, _ = exchange(conn, turnOf("u", "stuck"), null, null) }()
	<-h.chat.started
	_ = conn.CloseWrite() // the command was killed
	for range 100 {
		if a, _, _ := h.ask(request{Kind: kindQuit}); a == answerQuit {
			h.waitEnd()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("a page that ignores Ctrl+C blocks the server")
}

func TestOldBuildAndIdleQuit(t *testing.T) {
	h := start(t, time.Minute)
	if a, _, _ := h.ask(request{Kind: kindTurn, Build: "b2", Message: "x"}); a != answerStale {
		t.Fatalf("answer %q, want stale", a)
	}
	h.waitEnd()
	start(t, 50*time.Millisecond).waitEnd()
}
