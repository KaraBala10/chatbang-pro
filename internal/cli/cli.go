package cli

import (
	"fmt"
	"strings"

	"github.com/KaraBala10/chatbang-pro/internal/background"
)

// Options holds parsed command-line flags.
type Options struct {
	WantConfig    bool
	WantHelp      bool
	WantInstances bool
	WantStop      bool
	WantDoctor    bool
	Files         []string // to attach
	WantServe     bool
	Headless      bool
	TemporaryChat bool
	CustomGPT     string
	Message       string
	MessageFlag   bool
	Err           error // first problem found while parsing
}

func flagValue(args []string, i int) (string, int, bool) {
	if i+1 >= len(args) {
		return "", i, false
	}
	return args[i+1], i + 1, true
}

func (o *Options) fail(format string, a ...any) {
	if o.Err == nil {
		o.Err = fmt.Errorf(format, a...)
	}
}

func setCustomGPT(opts *Options, value string) {
	opts.CustomGPT = strings.TrimSpace(value)
	if opts.CustomGPT == "" {
		opts.fail("--gpt requires a value")
	}
}

// Parse applies flags and modes. --config takes precedence over --help.
func Parse(args []string, headless bool) Options {
	opts := Options{Headless: headless}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--config":
			opts.WantConfig = true
		case "--help", "-h":
			opts.WantHelp = true
		case "--instances":
			opts.WantInstances = true
		case "--doctor":
			opts.WantDoctor = true
		case "--file", "-f":
			value, next, ok := flagValue(args, i)
			if !ok || strings.TrimSpace(value) == "" {
				opts.fail("%s requires a path", arg)
				continue
			}
			opts.Files = append(opts.Files, value)
			i = next
		case "--stop":
			opts.WantStop = true
		case background.ServeFlag:
			opts.WantServe = true
		case "--headless":
			opts.Headless = true
		case "--no-headless":
			opts.Headless = false
		case "--temporary-chat", "--temp":
			opts.TemporaryChat = true
		case "--gpt", "--custom-gpt", "-g":
			value, next, ok := flagValue(args, i)
			if !ok {
				opts.fail("%s requires a value", arg)
				continue
			}
			setCustomGPT(&opts, value)
			i = next
		case "--message", "-m":
			opts.MessageFlag = true
			value, next, ok := flagValue(args, i)
			if ok {
				opts.Message = value
				i = next
			}
		default:
			if value, ok := strings.CutPrefix(arg, "--gpt="); ok {
				setCustomGPT(&opts, value)
			} else if value, ok := strings.CutPrefix(arg, "--custom-gpt="); ok {
				setCustomGPT(&opts, value)
			} else if value, ok := strings.CutPrefix(arg, "--message="); ok {
				opts.MessageFlag = true
				opts.Message = value
			} else if value, ok := strings.CutPrefix(arg, "--file="); ok && value != "" {
				opts.Files = append(opts.Files, value)
			} else {
				opts.fail("unknown argument %q", arg)
			}
		}
	}
	if opts.MessageFlag && strings.TrimSpace(opts.Message) == "" {
		opts.fail("--message requires a value")
	}
	if len(opts.Files) > 0 && !opts.MessageFlag {
		opts.fail("--file needs a question: add -m \"…\" (in a chat, write @path instead)")
	}
	return opts
}

// IsExitCommand reports whether the user typed a quit command.
func IsExitCommand(prompt string) bool {
	switch strings.ToLower(strings.TrimSpace(prompt)) {
	case "exit", "quit", "q", ":q", "/exit", "/quit":
		return true
	default:
		return false
	}
}
