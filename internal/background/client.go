package background

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/fatih/color"
)

const (
	startTimeout = 5 * time.Second
	quitTimeout  = 12 * time.Second
)

// ErrUnavailable means the command should be run without the background browser.
var ErrUnavailable = errors.New("background browser is not available")

// ServeFlag starts the server; it is not meant to be typed by hand.
const ServeFlag = "--background-server"

// Send answers one prompt through the background browser, starting it when
// needed, and returns the exit code of the command.
func Send(stateDir, build, chatURL, message string, files []string) (int, error) {
	req := request{Kind: kindTurn, Build: build, ChatURL: chatURL, Message: message, Files: files, NoColor: color.NoColor}
	for range 2 {
		conn, err := connect(stateDir)
		if err != nil {
			return 0, ErrUnavailable
		}
		answer, err := exchange(conn, req, os.Stdout, os.Stderr)
		conn.Close()
		if err != nil {
			return 0, err
		}
		switch answer {
		case answerBusy:
			return 0, ErrUnavailable
		case answerStale:
			waitGone(stateDir)
			continue
		}
		code, err := strconv.Atoi(answer)
		if err != nil {
			return 0, ErrUnavailable
		}
		return code, nil
	}
	return 0, ErrUnavailable
}

// Stop asks an idle server to quit and waits until its browser is closed.
// It reports whether one was stopped.
func Stop(stateDir string) (bool, error) {
	conn, err := dial(stateDir)
	if err != nil {
		return false, nil
	}
	defer conn.Close()
	answer, err := exchange(conn, request{Kind: kindQuit}, os.Stdout, os.Stderr)
	if err != nil {
		return false, err
	}
	if answer == answerBusy {
		return false, errors.New("the background browser is answering a prompt; try again when it is done")
	}
	waitGone(stateDir)
	return true, nil
}

func dial(stateDir string) (*net.UnixConn, error) {
	return net.DialUnix("unix", nil, &net.UnixAddr{Name: socketPath(stateDir), Net: "unix"})
}

// waitGone waits for a quitting server; it removes its socket as the last step.
func waitGone(stateDir string) {
	deadline := time.Now().Add(quitTimeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socketPath(stateDir)); os.IsNotExist(err) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func connect(stateDir string) (*net.UnixConn, error) {
	if conn, err := dial(stateDir); err == nil {
		return conn, nil
	}
	if err := spawn(stateDir); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(startTimeout)
	for {
		conn, err := dial(stateDir)
		if err == nil || time.Now().After(deadline) {
			return conn, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func spawn(stateDir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(filepath.Join(stateDir, "background.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	cmd := exec.Command(exe, ServeFlag)
	cmd.Dir = "/"
	cmd.Stdout, cmd.Stderr = logFile, logFile
	// Its own session: closing the terminal or Ctrl+C must not reach it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// exchange sends req with the files the reply goes to and waits for the
// answer. Ctrl+C is passed on, and the server then prints the partial reply.
func exchange(conn *net.UnixConn, req request, stdout, stderr *os.File) (string, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	rights := syscall.UnixRights(int(stdout.Fd()), int(stderr.Fd()))
	if _, _, err := conn.WriteMsgUnix([]byte{1}, rights, nil); err != nil {
		return "", ErrUnavailable
	}
	if _, err := conn.Write(append(data, '\n')); err != nil {
		return "", ErrUnavailable
	}

	sigs := make(chan os.Signal, 1)
	done := make(chan struct{})
	defer close(done)
	if req.Kind == kindTurn {
		signal.Notify(sigs, os.Interrupt)
		defer signal.Stop(sigs)
	}
	go func() {
		for pressed := 0; ; pressed++ {
			select {
			case <-done:
				return
			case <-sigs:
				if pressed > 0 { // asked twice: leave now, the server notices
					os.Exit(130)
				}
				_, _ = conn.Write([]byte(stopLine))
			}
		}
	}()

	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return "", errors.New("the background browser stopped unexpectedly; try again")
	}
	return strings.TrimSpace(line), nil
}
