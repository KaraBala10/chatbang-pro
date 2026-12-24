package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fatih/color"
	"golang.org/x/term"

	"github.com/KaraBala10/chatbang-pro/internal/background"
	"github.com/KaraBala10/chatbang-pro/internal/chaturl"
	"github.com/KaraBala10/chatbang-pro/internal/cli"
	"github.com/KaraBala10/chatbang-pro/internal/config"
	"github.com/KaraBala10/chatbang-pro/internal/help"
	"github.com/KaraBala10/chatbang-pro/internal/input"
	"github.com/KaraBala10/chatbang-pro/internal/prompt"
	"github.com/KaraBala10/chatbang-pro/internal/session"
)

// Run is the application entry point. It returns the process exit code.
func Run(version string, args []string) int {
	usr, err := user.Current()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error fetching user info:", err)
		return 1
	}

	if os.Getenv("NO_COLOR") != "" { // https://no-color.org
		color.NoColor = true
	}
	paths := config.PathsForHome(usr.HomeDir)

	opts := cli.Parse(args, true)
	if opts.Err != nil && !opts.WantHelp {
		fmt.Fprintf(os.Stderr, "%v\nRun chatbang-pro --help to see the available flags.\n", opts.Err)
		return 2
	}
	if opts.WantHelp {
		help.Print(paths.File)
		return 0
	}

	if err = os.MkdirAll(paths.Dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "Error creating config directory:", err)
		return 1
	}

	if opts.WantInstances {
		count, err := config.RunningInstanceCount(paths.Dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error reading instances:", err)
			return 1
		}
		fmt.Printf("%d chatbang-pro instance(s) running\n", count)
		return 0
	}

	if opts.WantStop {
		stopped, err := background.Stop(paths.Dir)
		switch {
		case err != nil:
			fmt.Fprintln(os.Stderr, err)
			return 1
		case stopped:
			fmt.Println("Background browser closed.")
		default:
			fmt.Println("No background browser is running.")
		}
		return 0
	}

	configFile, err := os.OpenFile(paths.File, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error opening config file:", err)
		return 1
	}
	defer configFile.Close()

	if _, err = configFile.Seek(0, io.SeekStart); err != nil {
		fmt.Fprintln(os.Stderr, "Error reading config file:", err)
		return 1
	}
	settings := config.Parse(configFile)
	resolved, updated, err := config.ResolveBrowser(settings.Browser, usr.HomeDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, "Install Chromium, Chrome, Edge, or Brave, or edit the config at", paths.File)
		return 1
	}
	profile := config.ProfileDir(usr.HomeDir, resolved, settings.Profile)
	if updated || settings.Browser != resolved || settings.Profile != profile {
		fmt.Fprintf(os.Stderr, "Using browser %s\n", resolved)
		if profile != paths.Profile {
			fmt.Fprintf(os.Stderr, "Using profile %s\n", profile)
		}
		if _, err = configFile.Seek(0, io.SeekStart); err != nil {
			fmt.Fprintln(os.Stderr, "Error writing config file:", err)
			return 1
		}
		if err = configFile.Truncate(0); err != nil {
			fmt.Fprintln(os.Stderr, "Error writing config file:", err)
			return 1
		}
		if _, err = io.WriteString(configFile, config.Format(config.Settings{
			Browser:   resolved,
			Headless:  settings.Headless,
			Profile:   profile,
			KeepAlive: settings.KeepAlive,
			History:   settings.History,
		})); err != nil {
			fmt.Fprintln(os.Stderr, "Error writing config file:", err)
			return 1
		}
	}
	defaultBrowser := resolved

	opts = cli.Parse(args, settings.Headless)
	build := background.Build(version, resolved, profile, settings.KeepAlive.String())
	if opts.WantServe {
		return serve(paths, resolved, profile, build, settings.KeepAlive)
	}
	if opts.WantConfig {
		if _, err := background.Stop(paths.Dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		stopSignals := cleanupOnSignal(func() { config.ReleaseProfile(profile) }, nil)
		defer stopSignals()
		if err := session.Setup(defaultBrowser, profile, usr.HomeDir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}

	headless := opts.Headless
	if opts.WantDoctor {
		if _, err := background.Stop(paths.Dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("chatbang-pro %s\nConfig: %s\n\n", version, paths.File)
		inst, err := config.AcquireChatProfile(paths.Dir, profile)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer inst.Release()
		stopSignals := cleanupOnSignal(func() {
			config.ReleaseProfile(inst.ProfileDir())
			inst.Release()
		}, nil)
		defer stopSignals()
		if !session.Doctor(os.Stdout, defaultBrowser, inst.ProfileDir(), paths.Images, paths.Files, headless) {
			return 1
		}
		return 0
	}
	chatTarget, err := chaturl.Resolve(opts.TemporaryChat, opts.CustomGPT)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if opts.CustomGPT != "" {
		fmt.Fprintf(os.Stderr, "Custom GPT: %s\n", chatTarget)
	}
	if chaturl.IsTemporary(chatTarget) {
		fmt.Fprintln(os.Stderr, "Temporary chat mode — conversations are not saved to history.")
	}

	message, files, cleanup, err := collectInput(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer cleanup()

	if opts.MessageFlag && headless && settings.KeepAlive > 0 {
		code, err := background.Send(paths.Dir, build, chatTarget, message, files)
		if err == nil {
			return code
		}
		if !errors.Is(err, background.ErrUnavailable) {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	} else {
		// Free the main profile; a busy one is left alone and we take another.
		_, _ = background.Stop(paths.Dir)
	}

	fmt.Fprintf(os.Stderr, "chatbang-pro %s\n", version)
	fmt.Fprintln(os.Stderr, "Starting browser and opening ChatGPT…")

	inst, err := config.AcquireChatProfile(paths.Dir, profile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer inst.Release()
	runProfile := inst.ProfileDir()
	if inst.Slot() > 0 {
		fmt.Fprintf(os.Stderr, "Instance %d — using extra browser profile (slot %d)\n", inst.Slot()+1, inst.Slot())
		fmt.Fprintf(os.Stderr, "Another chatbang-pro is already running; quit it first to reuse the main profile.\n")
	}

	// The browser runs in its own session, so nothing else stops it when this
	// process is killed.
	stopSignals := cleanupOnSignal(func() {
		config.ReleaseProfile(runProfile)
		inst.Release()
	}, session.InTurn)
	defer stopSignals()

	sess, err := session.New(defaultBrowser, runProfile, paths.Images, paths.Files, headless, chatTarget)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer sess.Close()

	if opts.MessageFlag {
		if err := sess.RunTurn(message, files); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}

	fmt.Fprintln(os.Stderr, "Ready — start chatting below.")
	historyFile := filepath.Join(paths.Dir, "history")
	if !settings.History || chaturl.IsTemporary(chatTarget) {
		historyFile = "" // remember questions only until exit
	}
	err = prompt.Loop(prompt.OpenHistory(historyFile), cli.IsExitCommand, func(text string) error {
		var files []string
		if term.IsTerminal(int(os.Stdin.Fd())) { // only for what a person typed
			text, files = input.Mentions(text)
		}
		err := sess.RunTurn(text, files)
		if err != nil && session.Recoverable(err) {
			fmt.Fprintln(os.Stderr, err)
			return nil
		}
		return err
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// collectInput gathers the prompt of a -m command, its files, and piped text.
func collectInput(opts cli.Options) (message string, files []string, cleanup func(), err error) {
	cleanup = func() {}
	if !opts.MessageFlag {
		return "", nil, cleanup, nil
	}
	if files, err = input.Files(opts.Files); err != nil {
		return "", nil, cleanup, err
	}
	piped, err := input.Piped(os.Stdin, os.Stderr)
	if err != nil {
		return "", nil, cleanup, err
	}
	message, attach := input.WithPiped(strings.TrimSpace(opts.Message), piped)
	if attach != "" {
		dir, err := os.MkdirTemp("", "chatbang-input-*")
		if err != nil {
			return "", nil, cleanup, err
		}
		cleanup = func() { _ = os.RemoveAll(dir) }
		path := filepath.Join(dir, "input.txt")
		if err := os.WriteFile(path, []byte(attach), 0o600); err != nil {
			cleanup()
			return "", nil, func() {}, err
		}
		files = append(files, path)
	}
	return message, files, cleanup, nil
}

// backgroundChat is a session together with the profile slot it occupies.
type backgroundChat struct {
	*session.Session
	inst *config.ChatInstance
}

func (c backgroundChat) Close() {
	c.Session.Close()
	c.inst.Release()
}

// serve runs the background browser used by -m commands.
func serve(paths config.Paths, browser, profile, build string, idle time.Duration) int {
	if idle <= 0 {
		return 0
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	stop := make(chan struct{})
	go func() {
		<-sigs
		close(stop)
	}()
	server := &background.Server{
		StateDir: paths.Dir,
		Build:    build,
		Idle:     idle,
		NewChat: func(url string) (background.Chat, error) {
			inst, err := config.AcquireChatProfile(paths.Dir, profile)
			if err != nil {
				return nil, err
			}
			sess, err := session.New(browser, inst.ProfileDir(), paths.Images, paths.Files, true, url)
			if err != nil {
				inst.Release()
				return nil, err
			}
			return backgroundChat{sess, inst}, nil
		},
	}
	if err := server.Run(stop); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// cleanupOnSignal runs cleanup and exits when the process is asked to stop.
// SIGINT is left alone while busy reports true: a running turn handles it.
func cleanupOnSignal(cleanup func(), busy func() bool) (stop func()) {
	sigs := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for {
			select {
			case <-done:
				return
			case sig := <-sigs:
				if sig == os.Interrupt && busy != nil && busy() {
					continue
				}
				prompt.RestoreTerminal()
				cleanup()
				code := 1
				if n, ok := sig.(syscall.Signal); ok {
					code = 128 + int(n)
				}
				os.Exit(code)
			}
		}
	}()
	return func() {
		signal.Stop(sigs)
		close(done)
	}
}
