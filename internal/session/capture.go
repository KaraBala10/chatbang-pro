package session

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

var fileDownloadPath = regexp.MustCompile(`/backend-api/files/download/(file[-_][A-Za-z0-9]+)`)

type conversationCapture struct {
	mu              sync.Mutex
	uploads         map[string]bool // ids of files sent with prompts
	pending         *pendingConv
	pendingImageIDs map[network.RequestID]string
	finishedImages  []network.RequestID
	onText          func(id, text string, whole bool) // gets the answer while it is written
	fileIDs         []string                          // files the page asked to download this turn
}

type pendingConv struct {
	once      sync.Once
	seenOnce  sync.Once
	done      chan struct{}
	seen      chan struct{}
	requestID network.RequestID
	status    int64
	stream    bool
	body      string
	err       error
	live      *liveStream
}

func listenConversation(ctx context.Context) *conversationCapture {
	cap := &conversationCapture{
		pendingImageIDs: map[network.RequestID]string{},
		uploads:         map[string]bool{},
	}
	chromedp.ListenTarget(ctx, func(ev any) {
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			if e.Request == nil {
				return
			}
			if isConversationPOST(e.Request.Method, e.Request.URL) {
				cap.noteConversation(e.RequestID, false, 0)
				return
			}
			if e.Request.Method == http.MethodPut {
				cap.noteUploads(fileKeys(e.Request.URL))
				return
			}
			if isLikelyGeneratedImage(e.Request.URL) {
				cap.mu.Lock()
				if m := fileDownloadPath.FindStringSubmatch(e.Request.URL); m != nil {
					cap.fileIDs = append(cap.fileIDs, m[1])
				}
				cap.pendingImageIDs[e.RequestID] = e.Request.URL
				cap.mu.Unlock()
			}
		case *network.EventResponseReceived:
			mime := ""
			status := int64(0)
			respURL := ""
			if e.Response != nil {
				mime = e.Response.MimeType
				status = e.Response.Status
				respURL = e.Response.URL
			}
			stream := strings.Contains(strings.ToLower(mime), "event-stream")
			if stream && isConversationPOST("POST", respURL) {
				cap.noteConversation(e.RequestID, true, status)
				cap.startLive(ctx, e.RequestID)
			} else {
				cap.mu.Lock()
				p := cap.pending
				if p != nil && p.requestID == e.RequestID {
					p.status = status
				}
				cap.mu.Unlock()
			}
			cap.mu.Lock()
			if isLikelyGeneratedImage(respURL) {
				cap.pendingImageIDs[e.RequestID] = respURL
			}
			cap.mu.Unlock()
		case *network.EventDataReceived:
			cap.liveData(e.RequestID, e.Data)
		case *network.EventLoadingFinished:
			cap.noteImageFinished(e.RequestID)
			if cap.matchesPending(e.RequestID) {
				id := e.RequestID
				go cap.complete(ctx, id, nil)
			}
		case *network.EventLoadingFailed:
			if !cap.matchesPending(e.RequestID) {
				return
			}
			msg := e.ErrorText
			if msg == "" {
				msg = "conversation request failed"
			}
			id := e.RequestID
			go cap.complete(ctx, id, errors.New(msg))
		}
	})
	return cap
}

func (c *conversationCapture) noteConversation(id network.RequestID, stream bool, status int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pending
	if p == nil {
		return
	}
	if p.requestID != "" && p.requestID != id && (p.stream && !stream) {
		return
	}
	p.requestID = id
	if status != 0 {
		p.status = status
	}
	if stream {
		p.stream = true
	}
	p.seenOnce.Do(func() { close(p.seen) })
}

// Files are named file_<32 hex digits>; upload addresses have the same digits as
// a UUID. Other UUIDs in an address (conversation, account) are not files.
var fileName = regexp.MustCompile(`file[-_]([A-Za-z0-9]{8,})|/files/([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})`)

// fileKeys returns the files named in s, in one form for both ways of naming.
func fileKeys(s string) []string {
	var keys []string
	for _, m := range fileName.FindAllStringSubmatch(s, -1) {
		keys = append(keys, m[1]+strings.ReplaceAll(m[2], "-", ""))
	}
	return keys
}

// noteUploads remembers files sent with a prompt: the page downloads those again
// to show them, which must not be mistaken for a generated picture.
func (c *conversationCapture) noteUploads(keys []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		c.uploads[k] = true
	}
}

// isUpload needs c.mu held.
func (c *conversationCapture) isUpload(url string) bool {
	for _, k := range fileKeys(url) {
		if c.uploads[k] {
			return true
		}
	}
	return false
}

// liveStream follows the body of a conversation request as it arrives.
type liveStream struct {
	mu     sync.Mutex
	id     network.RequestID
	ready  bool     // the part received before streaming was turned on is in
	queue  [][]byte // pieces that arrived before that
	reader sseReader
	onText func(id, text string, whole bool)
	onSent func(files []string) // files that are part of the prompt
}

func (l *liveStream) feed(pieces ...[]byte) {
	for _, p := range pieces {
		l.reader.feed(p)
	}
	if len(l.reader.state.sent) > 0 {
		l.onSent(l.reader.state.sent)
		l.reader.state.sent = nil
	}
	if id, text, whole := l.reader.visible(); text != "" && l.onText != nil {
		l.onText(id, text, whole)
	}
}

// answer returns the reply as ChatGPT sent it, once that is complete. It is
// exact and does not depend on what the page looks like.
func (c *conversationCapture) answer(p *pendingConv) (parsedTurn, bool) {
	c.mu.Lock()
	live := p.live
	c.mu.Unlock()
	if live == nil {
		return parsedTurn{}, false
	}
	live.mu.Lock()
	defer live.mu.Unlock()
	_, text, whole := live.reader.visible()
	if text = strings.TrimSpace(text); !whole || text == "" {
		return parsedTurn{}, false
	}
	turn := live.reader.turn
	turn.Text = text
	turn.exact = true
	return turn, true
}

func (c *conversationCapture) startLive(ctx context.Context, id network.RequestID) {
	c.mu.Lock()
	p, onText := c.pending, c.onText
	if p == nil || p.requestID != id || p.live != nil {
		c.mu.Unlock()
		return
	}
	l := &liveStream{id: id, onText: onText, onSent: c.noteUploads}
	p.live = l
	c.mu.Unlock()
	go func() { // event handlers must not wait for the browser
		var first []byte
		err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			var err error
			first, err = network.StreamResourceContent(id).Do(ctx)
			return err
		}))
		if err != nil {
			return // the reply is printed when it is complete, as usual
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		l.ready = true
		l.feed(append([][]byte{first}, l.queue...)...)
		l.queue = nil
	}()
}

func (c *conversationCapture) liveData(id network.RequestID, data string) {
	if data == "" {
		return
	}
	c.mu.Lock()
	var l *liveStream
	if c.pending != nil && c.pending.live != nil && c.pending.live.id == id {
		l = c.pending.live
	}
	c.mu.Unlock()
	if l == nil {
		return
	}
	piece, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ready {
		l.queue = append(l.queue, piece)
		return
	}
	l.feed(piece)
}

func (c *conversationCapture) matchesPending(id network.RequestID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pending != nil && c.pending.requestID != "" && c.pending.requestID == id
}

func (c *conversationCapture) noteImageFinished(id network.RequestID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.pendingImageIDs[id]; !ok {
		return
	}
	c.finishedImages = append(c.finishedImages, id)
}

func (c *conversationCapture) begin() *pendingConv {
	p := &pendingConv{done: make(chan struct{}), seen: make(chan struct{})}
	c.mu.Lock()
	c.pending = p
	c.pendingImageIDs = map[network.RequestID]string{}
	c.finishedImages = nil
	c.fileIDs = nil
	c.mu.Unlock()
	return p
}

func (c *conversationCapture) complete(ctx context.Context, id network.RequestID, err error) {
	c.mu.Lock()
	p := c.pending
	if p == nil || p.requestID != id {
		c.mu.Unlock()
		return
	}
	if err != nil {
		p.err = err
		c.mu.Unlock()
		p.once.Do(func() { close(p.done) })
		return
	}
	c.mu.Unlock()

	raw, readErr := readNetworkBody(ctx, id)

	c.mu.Lock()
	if c.pending != p || p.requestID != id {
		c.mu.Unlock()
		return
	}
	p.body = raw
	if readErr != nil {
		p.err = readErr
	}
	c.mu.Unlock()
	p.once.Do(func() { close(p.done) })
}

func (c *conversationCapture) setOnText(fn func(id, text string, whole bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onText = fn
}

func (c *conversationCapture) imageFileIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []string
	for _, id := range c.fileIDs {
		if !c.isUpload(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *conversationCapture) sawImageGen() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, url := range c.pendingImageIDs {
		if !c.isUpload(url) {
			return true
		}
	}
	return false
}

func (c *conversationCapture) wait(ctx context.Context, p *pendingConv, baseline responseStatus, lastStatus *string, live *livePrinter, expectImage bool, stop <-chan struct{}) (parsedTurn, bool) {
	if c == nil || p == nil {
		return parsedTurn{}, false
	}

	if lastStatus == nil {
		var local string
		lastStatus = &local
	}
	seen := false
	streamDone := false
	failed := false // waitForResponse reads the notice and reports it
	select {
	case <-p.seen:
		seen = true
	default:
	}
	select {
	case <-p.done:
		streamDone = true
	default:
	}

	tick := func() (parsedTurn, bool) {
		status, err := readResponseStatus(ctx, baseline)
		if err != nil {
			return parsedTurn{}, false
		}
		if noAnswer(baseline, status) != nil {
			failed = true
			return parsedTurn{}, false
		}
		if !live.active() {
			printChatStatus(status, lastStatus)
		}
		if imageGenFailed(status) {
			if status.Generating || status.ImageGenerating {
				return parsedTurn{}, false
			}
			if text, ok := grabReplyText(ctx, status); ok {
				return parsedTurn{Text: text}, true
			}
			msg := strings.TrimSpace(status.Tail)
			if msg == "" {
				msg = strings.TrimSpace(status.StatusLine)
			}
			if msg != "" {
				return parsedTurn{Text: msg}, true
			}
		}
		if newImageThisTurn(baseline, status) && !status.ImageGenerating && !status.Generating {
			return parsedTurn{HasImage: true}, true
		}
		waitingImage := expectImage || c.sawImageGen() || status.ImagePending || status.ImageGenerating
		if waitingImage && !newImageThisTurn(baseline, status) && !status.HasImage {
			if streamDone {
				if turn, ok := c.readTurn(ctx, p); ok && turn.HasImage {
					return turn, true
				}
			}
			return parsedTurn{}, false
		}
		if streamDone && streamCaptureReady(status) {
			if turn, ok := c.readTurn(ctx, p); ok {
				if turn.HasImage || !(status.ImageGenerating || status.ImagePending) {
					return turn, true
				}
			}
		}
		if replyFinished(baseline, status) {
			if turn, ok := c.answer(p); ok {
				return turn, true
			}
			if text, ok := grabReplyText(ctx, status); ok {
				return parsedTurn{Text: text}, true
			}
		}
		return parsedTurn{}, false
	}

	if turn, ok := tick(); ok {
		return turn, true
	}
	seenTimer := time.NewTimer(captureSeenTimeout)
	defer seenTimer.Stop()
	ticker := time.NewTicker(pollIntervalDone)
	defer ticker.Stop()
	// Closed channels are always ready; nil them after the first receive or
	// this loop spins and floods the browser with status queries.
	seenCh, doneCh := p.seen, p.done
	for {
		select {
		case <-stop:
			return parsedTurn{}, false
		case <-ctx.Done():
			return parsedTurn{}, false
		case <-seenCh:
			seenCh = nil
			seen = true
			if !seenTimer.Stop() {
				select {
				case <-seenTimer.C:
				default:
				}
			}
		case <-seenTimer.C:
			if !seen {
				return parsedTurn{}, false
			}
		case <-doneCh:
			doneCh = nil
			streamDone = true
			if turn, ok := tick(); ok {
				return turn, true
			}
		case <-ticker.C:
			if turn, ok := tick(); ok {
				return turn, true
			}
			if failed {
				return parsedTurn{}, false
			}
			if !streamDone {
				continue
			}
			status, err := readResponseStatus(ctx, baseline)
			if err == nil && !streamCaptureReady(status) {
				continue
			}
			return c.readTurn(ctx, p)
		}
	}
}

func (c *conversationCapture) readTurn(ctx context.Context, p *pendingConv) (parsedTurn, bool) {
	c.mu.Lock()
	id := p.requestID
	status := p.status
	err := p.err
	body := p.body
	c.mu.Unlock()
	if err != nil || (status != 0 && status != 200) || id == "" {
		return parsedTurn{}, false
	}
	raw := body
	if strings.TrimSpace(raw) == "" {
		got, readErr := readNetworkBody(ctx, id)
		if readErr != nil || strings.TrimSpace(got) == "" {
			return parsedTurn{}, false
		}
		raw = got
	}
	turn := parseConversationSSE(raw)
	if turn.Text == "" && !turn.HasImage {
		return parsedTurn{}, false
	}
	return turn, true
}

func (c *conversationCapture) drainImageBytes(ctx context.Context) [][]byte {
	c.mu.Lock()
	var ids []network.RequestID
	for _, id := range c.finishedImages {
		if !c.isUpload(c.pendingImageIDs[id]) {
			ids = append(ids, id)
		}
	}
	c.finishedImages = nil
	c.mu.Unlock()
	var out [][]byte
	for _, id := range ids {
		raw, err := readNetworkBody(ctx, id)
		if err != nil || len(raw) < minGeneratedImageBytes {
			continue
		}
		b := []byte(raw)
		if !isValidImageBytes(b) {
			continue
		}
		out = append(out, b)
	}
	return out
}

func readNetworkBody(ctx context.Context, id network.RequestID) (string, error) {
	var body []byte
	err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		body, err = network.GetResponseBody(id).Do(ctx)
		return err
	}))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func enableNetwork() chromedp.Action {
	const buf = 64 * 1024 * 1024
	return network.Enable().
		WithMaxTotalBufferSize(buf).
		WithMaxResourceBufferSize(buf)
}

func isConversationPOST(method, rawURL string) bool {
	if !strings.EqualFold(method, "POST") {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host != "chatgpt.com" && host != "www.chatgpt.com" && !strings.HasSuffix(host, ".chatgpt.com") && host != "chat.openai.com" {
		return false
	}
	path := strings.ToLower(strings.TrimSuffix(u.EscapedPath(), "/"))
	for _, skip := range []string{"sentinel", "gen_title", "requirements", "/prepare", "/init", "autocomplet"} {
		if strings.Contains(path, skip) {
			return false
		}
	}
	return strings.HasSuffix(path, "/conversation")
}
