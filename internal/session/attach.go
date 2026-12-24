package session

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/chromedp"
)

const (
	uploadTimeout  = 5 * time.Minute
	staleUploadAge = 24 * time.Hour

	attachRetryAfter  = 2 * time.Second
	attachShownWithin = 45 * time.Second
)

// Page inputs for any kind of file, newest layout first.
var fileInputs = []string{
	`form[data-chatgpt-composer] input[type="file"][multiple]:not([accept])`,
	`#upload-files`,
	`form input[type="file"][multiple]:not([accept])`,
	`input[type="file"][multiple]`,
}

// stageFiles makes files readable for the browser under their own names. A Snap
// browser sees neither /tmp nor hidden directories.
func (s *Session) stageFiles(files []string) (staged []string, cleanup func(), err error) {
	root := filepath.Join(filepath.Dir(s.filesDir), "uploads")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, nil, err
	}
	removeStaleUploads(root)
	dir, err := os.MkdirTemp(root, "")
	if err != nil {
		return nil, nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	for i, f := range files {
		// One directory each, as two files may have the same name.
		sub := filepath.Join(dir, fmt.Sprint(i))
		dst := filepath.Join(sub, filepath.Base(f))
		if err := os.Mkdir(sub, 0o700); err == nil {
			err = copyUpload(f, dst)
		}
		if err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("attach %s: %w", f, err)
		}
		staged = append(staged, dst)
	}
	return staged, cleanup, nil
}

func copyUpload(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// removeStaleUploads clears copies left behind by a killed process.
func removeStaleUploads(root string) {
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && e.IsDir() && time.Since(info.ModTime()) > staleUploadAge {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

func findFileInput(ctx context.Context) (cdp.NodeID, error) {
	var id cdp.NodeID
	err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		root, err := dom.GetDocument().WithDepth(0).Do(ctx)
		if err != nil {
			return err
		}
		for _, sel := range fileInputs {
			if id, err = dom.QuerySelector(root.NodeID, sel).Do(ctx); err == nil && id != 0 {
				return nil
			}
		}
		return errAttach{"ChatGPT's page has no place to attach files; run chatbang-pro --doctor"}
	}))
	return id, err
}

// errAttach is a problem with an attachment; the chat itself is fine.
type errAttach struct{ reason string }

func (e errAttach) Error() string { return e.reason }

// attachFiles puts files into the composer. waitUploads must follow once the
// prompt is filled in.
func attachFiles(ctx context.Context, files []string) error {
	id, err := findFileInput(ctx)
	if err != nil {
		return err
	}
	return chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return dom.SetFileInputFiles(files).WithNodeID(id).Do(ctx)
	}))
}

type uploadState struct {
	Ready  bool   `json:"ready"`
	Tiles  int    `json:"tiles"`
	Notice string `json:"notice"`
}

// waitUploads waits until ChatGPT accepted the attachments: with a prompt filled
// in, its send button stays off for as long as something is being uploaded.
func waitUploads(ctx context.Context, files []string, stop <-chan struct{}) error {
	js := `(() => {
		` + jsComposer + `
		const list = document.querySelector('[data-composer-attachments]');
		const tiles = list ? (list.firstElementChild?.children.length || 0) : -1;
		const notice = [...document.querySelectorAll('[role="alert"], [role="alertdialog"], [role="dialog"]')]
			.filter((n) => !n.closest('form, [data-turn-key], [inert]')).map((n) => (n.innerText || "").replace(/\s+/g, " ").trim())
			.filter((t) => t.length > 3 && t.length < 300).pop() || "";
		return { ready: isSendableControl(composerButton()), tiles, notice };
	})()`
	start := time.Now()
	handed := start
	shown, ready := false, 0
	for time.Since(start) < uploadTimeout {
		if waitOrStop(pollIntervalActive, stop) {
			return errStopped
		}
		var st uploadState
		if err := chromedp.Run(ctx, chromedp.Evaluate(js, &st)); err != nil {
			return err
		}
		if st.Tiles < 0 { // older layout: only the send button tells
			st.Tiles = len(files)
		}
		if st.Tiles >= len(files) {
			shown = true
		}
		// Until the account has loaded, the page silently ignores files. Hand
		// them over again until they show up.
		if st.Tiles == 0 && !shown && time.Since(handed) > attachRetryAfter && time.Since(start) < attachShownWithin {
			handed = time.Now()
			if err := attachFiles(ctx, files); err != nil {
				return err
			}
			continue
		}
		// A refused file (too big, daily limit reached) disappears again.
		if st.Tiles < len(files) && (shown || time.Since(start) > attachShownWithin) {
			if st.Notice == "" {
				st.Notice = "no reason was given; the file may be too large or your upload limit reached"
			}
			return errAttach{"ChatGPT did not accept the attachment: " + st.Notice}
		}
		if st.Ready && shown {
			if ready++; ready >= 2 { // not just the moment before the upload starts
				return nil
			}
		} else {
			ready = 0
		}
	}
	return errAttach{fmt.Sprintf("the attachment was not uploaded within %s", uploadTimeout)}
}
