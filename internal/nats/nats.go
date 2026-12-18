package nats

import (
	"errors"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"

	"github.com/eclipse-iofog/nats-server/internal/config"
	execpkg "github.com/eclipse-iofog/nats-server/internal/exec"
)

type Server struct {
	cmd *exec.Cmd
	mu  sync.Mutex
}

// Start starts nats-server with the given server config file path. The process environment
// is preserved so that placeholders like $SERVER_NAME in the config are resolved. workDir
// is set to the config file's directory so relative paths (e.g. include) resolve. When the
// process exits, the error (if any) is sent to exitCh.
//
// workDir, when not empty, replaces the config file's directory as the working directory:
// the wrapper starts from a copy of the last loaded config while the mounted one is
// invalid, and keeps relative paths resolving against the mounted config directory.
func (s *Server) Start(serverConfPath, workDir string, exitCh chan<- error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cmd != nil {
		return errors.New("nats-server already started")
	}

	bin := config.GetNatsServerBin()
	if workDir == "" {
		workDir = filepath.Dir(serverConfPath)
	}
	args := append([]string{"-c", serverConfPath}, FlagArgs()...)

	cmd, wait, err := execpkg.Start(bin, args, nil, workDir)
	if err != nil {
		return fmt.Errorf("failed to start nats-server: %w", err)
	}
	s.cmd = cmd

	go func() {
		err := wait()
		s.mu.Lock()
		s.cmd = nil
		s.mu.Unlock()
		if exitCh != nil {
			exitCh <- err
		}
	}()

	log.Printf("NATS server started with config %s", serverConfPath)
	return nil
}

// FlagArgs returns the command-line flags, other than -c, that the wrapper passes to
// nats-server. A reload check passes the same flags, so it compares like with like.
func FlagArgs() []string {
	if port := config.GetNatsMonitorPort(); port > 0 {
		return []string{"-m", strconv.Itoa(port)}
	}
	return nil
}

// Reload sends SIGHUP to the running nats-server process so it reloads config and certs.
func (s *Server) Reload() error {
	s.mu.Lock()
	cmd := s.cmd
	s.mu.Unlock()

	if cmd == nil || cmd.Process == nil {
		return errors.New("nats-server not running")
	}
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		return fmt.Errorf("failed to send SIGHUP: %w", err)
	}
	log.Print("Sent SIGHUP to nats-server for config reload")
	return nil
}

// Running reports whether the nats-server child process is running.
func (s *Server) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cmd != nil
}

// DumpAndStop sends SIGQUIT to the running nats-server process. nats-server does not
// handle SIGQUIT, so the Go runtime prints every goroutine stack to stderr, which the
// wrapper forwards to its log, and the process exits. The caller may then call Start again.
// It only signals the process when its PID is still pid, so a newer child is never hit.
func (s *Server) DumpAndStop(pid int) error {
	s.mu.Lock()
	cmd := s.cmd
	s.mu.Unlock()

	if cmd == nil || cmd.Process == nil {
		return errors.New("nats-server not running")
	}
	if cmd.Process.Pid != pid {
		return errors.New("nats-server was restarted since the probe")
	}
	if err := cmd.Process.Signal(syscall.SIGQUIT); err != nil {
		return fmt.Errorf("failed to send SIGQUIT: %w", err)
	}
	log.Print("Sent SIGQUIT to nats-server for a goroutine dump and restart")
	return nil
}

// Kill sends SIGKILL to the running nats-server process when its PID is still pid.
func (s *Server) Kill(pid int) error {
	s.mu.Lock()
	cmd := s.cmd
	s.mu.Unlock()

	if cmd == nil || cmd.Process == nil || cmd.Process.Pid != pid {
		return errors.New("nats-server process already gone")
	}
	if err := cmd.Process.Kill(); err != nil {
		return fmt.Errorf("failed to send SIGKILL: %w", err)
	}
	log.Print("Sent SIGKILL to nats-server")
	return nil
}

// Shutdown asks the running nats-server process to shut down, when its PID is still pid:
// SIGTERM for an immediate graceful shutdown, or SIGUSR2 for lame duck mode, in which
// nats-server stops accepting clients, moves the connected ones away over its
// lame_duck_duration, and then shuts down.
func (s *Server) Shutdown(pid int, lameDuck bool) error {
	s.mu.Lock()
	cmd := s.cmd
	s.mu.Unlock()

	if cmd == nil || cmd.Process == nil || cmd.Process.Pid != pid {
		return errors.New("nats-server not running")
	}
	sig, name := syscall.SIGTERM, "SIGTERM"
	if lameDuck {
		sig, name = syscall.SIGUSR2, "SIGUSR2 (lame duck mode)"
	}
	if err := cmd.Process.Signal(sig); err != nil {
		return fmt.Errorf("failed to send %s: %w", name, err)
	}
	log.Printf("Sent %s to nats-server for shutdown", name)
	return nil
}

// PID returns the PID of the running nats-server process, or 0 when none is running.
func (s *Server) PID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Stop sends SIGINT to the running nats-server process for graceful shutdown.
// The process will exit; the caller should wait for the exit on exitCh and may then call Start again (restart).
func (s *Server) Stop() error {
	s.mu.Lock()
	cmd := s.cmd
	s.mu.Unlock()

	if cmd == nil || cmd.Process == nil {
		return errors.New("nats-server not running")
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		return fmt.Errorf("failed to send SIGINT: %w", err)
	}
	log.Print("Sent SIGINT to nats-server for graceful stop (restart)")
	return nil
}
