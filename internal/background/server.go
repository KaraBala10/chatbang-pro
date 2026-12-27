package background

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fatih/color"
)

// stopGrace is how long a reply gets to end after Ctrl+C. It may still have to
// fetch the text written so far.
const stopGrace = 20 * time.Second

// Chat is a browser session that answers prompts.
type Chat interface {
	// Open shows a new, empty chat at url.
	Open(url string) error
	RunTurn(prompt string, files []string) error
	Interrupt()
	// Kill ends the browser from outside while RunTurn is still busy with it.
	Kill()
	Alive() bool
	Close()
}

// Server answers commands one at a time with a single browser.
type Server struct {
	StateDir string
	Build    string
	Idle     time.Duration // quit after this long without a command
	NewChat  func(url string) (Chat, error)
	grace    time.Duration // stopGrace unless a test sets it

	chat    Chat
	ready   string // url of the empty chat that is loaded, if any
	work    sync.Mutex
	busy    atomic.Bool          // a command was accepted and is not answered yet
	current atomic.Pointer[Chat] // the chat that is answering
	quit    chan struct{}
	quitOne sync.Once
}

// Run serves until idle, told to quit, or stop is closed. It returns nil at once
// when another server is already running.
func (s *Server) Run(stop <-chan struct{}) error {
	lock, err := os.OpenFile(filepath.Join(s.StateDir, "background.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil
	}

	path := socketPath(s.StateDir)
	_ = os.Remove(path) // left by a killed server; the lock proves nobody uses it
	old := syscall.Umask(0o177)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return err
	}
	ln.SetUnlinkOnClose(false)
	defer os.Remove(path)
	defer ln.Close()

	s.quit = make(chan struct{})
	if s.grace == 0 {
		s.grace = stopGrace
	}
	conns := make(chan *net.UnixConn)
	go func() {
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			select {
			case conns <- conn:
			case <-s.quit:
				// Too late for this server; the command starts a new one.
				if _, out, err := receive(conn, bufio.NewReader(conn)); err == nil {
					out.close()
					_, _ = fmt.Fprintln(conn, answerStale)
				}
				conn.Close()
			}
		}
	}()

	defer s.closeChat()
	defer s.work.Lock() // let a running command finish before closing the browser
	idle := time.NewTimer(s.Idle)
	defer idle.Stop()
	finished := make(chan struct{}, 1)
	active := 0
	for {
		select {
		case <-stop:
			s.quitOne.Do(func() { close(s.quit) })
			if chat := s.current.Load(); chat != nil {
				s.abandon(*chat, s.idleWork)
			}
			return nil
		case <-s.quit:
			return nil
		case <-idle.C:
			if active == 0 {
				s.quitOne.Do(func() { close(s.quit) })
				return nil
			}
		case conn := <-conns:
			active++
			go func() {
				s.handle(conn)
				select {
				case finished <- struct{}{}:
				case <-s.quit:
				}
			}()
		case <-finished:
			active--
			idle.Reset(s.Idle)
		}
	}
}

func (s *Server) handle(conn *net.UnixConn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	req, out, err := receive(conn, reader)
	if err != nil {
		return
	}
	defer out.close()
	answer := func(text string) { _, _ = fmt.Fprintln(conn, text) }

	// Only once: after the answer, the claim may already belong to the next command.
	release := sync.OnceFunc(func() { s.busy.Store(false) })
	if req.Kind == kindTurn {
		// Claimed on arrival, so a second command does not queue behind this one.
		if !s.busy.CompareAndSwap(false, true) {
			answer(answerBusy)
			return
		}
		defer release()
	} else if s.busy.Load() {
		answer(answerBusy)
		return
	}
	s.work.Lock() // at most waits for the next chat to load
	defer s.work.Unlock()
	select {
	case <-s.quit:
		answer(answerStale)
		return
	default:
	}
	if req.Kind == kindQuit || req.Build != s.Build {
		s.quitOne.Do(func() { close(s.quit) })
		if req.Kind == kindQuit {
			answer(answerQuit)
		} else {
			answer(answerStale)
		}
		return
	}

	err = s.turn(req, out, reader)
	release() // from here on the next command only waits for the page
	code := 0
	if err != nil {
		fmt.Fprintln(out.stderr, err)
		code = 1
	}
	// Whoever reads the command's output waits until every copy of it is closed.
	out.close()
	answer(fmt.Sprint(code))
	conn.Close()

	// The command is done; load the next chat while nobody is waiting for it.
	if s.chat != nil {
		if s.chat.Open(req.ChatURL) == nil {
			s.ready = req.ChatURL
		} else {
			s.closeChat() // the next command starts afresh
		}
	}
}

func (s *Server) turn(req request, out output, commands *bufio.Reader) (err error) {
	// The session prints to os.Stdout and os.Stderr. Turns never overlap, so
	// point them at the command's own terminal or pipe for its duration.
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = out.stdout, out.stderr
	defer func() { os.Stdout, os.Stderr = stdout, stderr }()
	color.NoColor = req.NoColor

	if s.chat != nil && !s.chat.Alive() {
		s.closeChat()
	}
	switch {
	case s.chat == nil:
		fmt.Fprintln(os.Stderr, "Starting browser and opening ChatGPT…")
		if s.chat, err = s.NewChat(req.ChatURL); err != nil {
			s.chat = nil
			return err
		}
	case s.ready != req.ChatURL:
		if err := s.chat.Open(req.ChatURL); err != nil {
			s.closeChat()
			return err
		}
	}
	s.ready = ""

	chat := s.chat
	s.current.Store(&chat)
	defer s.current.Store(nil)
	over := make(chan struct{})
	defer close(over)
	go func() {
		// "stop" means Ctrl+C; a closed connection means the command was killed.
		_, _ = commands.ReadString('\n')
		select {
		case <-over:
		default:
			s.abandon(chat, func() bool { return isClosed(over) })
		}
	}()
	if err := s.chat.RunTurn(req.Message, req.Files); err != nil {
		s.closeChat()
		return err
	}
	return nil
}

// abandon stops the reply being written. A page that does not react has its browser
// ended, or it would keep every later command waiting.
func (s *Server) abandon(chat Chat, done func() bool) {
	chat.Interrupt()
	go func() {
		for deadline := time.Now().Add(s.grace); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if done() {
				return
			}
		}
		chat.Kill()
	}()
}

func (s *Server) idleWork() bool { return !s.busy.Load() }

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func (s *Server) closeChat() {
	if s.chat != nil {
		s.chat.Close()
		s.chat = nil
	}
	s.ready = ""
}

// output is the stdout and stderr of the command being answered.
type output struct{ stdout, stderr *os.File }

func (o output) close() {
	o.stdout.Close()
	o.stderr.Close()
}

func receive(conn *net.UnixConn, reader *bufio.Reader) (request, output, error) {
	var req request
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	oob := make([]byte, syscall.CmsgSpace(2*4))
	n, oobn, _, _, err := conn.ReadMsgUnix(make([]byte, 1), oob)
	if err != nil {
		return req, output{}, err
	}
	msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil || n != 1 || len(msgs) != 1 {
		return req, output{}, errors.New("bad request")
	}
	fds, err := syscall.ParseUnixRights(&msgs[0])
	if err != nil {
		return req, output{}, err
	}
	for _, fd := range fds {
		syscall.CloseOnExec(fd)
	}
	if len(fds) != 2 {
		for _, fd := range fds {
			syscall.Close(fd)
		}
		return req, output{}, errors.New("bad request")
	}
	out := output{os.NewFile(uintptr(fds[0]), "stdout"), os.NewFile(uintptr(fds[1]), "stderr")}
	line, err := reader.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &req)
	}
	if err != nil {
		out.close()
	}
	return req, out, err
}
