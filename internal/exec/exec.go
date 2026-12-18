package exec

import (
	"bufio"
	"io"
	"log"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Start starts the command with the given args and optional extra environment variables.
// The process environment is always preserved: cmd.Env = append(os.Environ(), extraEnv...),
// so that placeholders like $SERVER_NAME in config files are resolved by the child.
// workDir is the working directory for the process (e.g. config file's directory); empty means current dir.
// Stdout and stderr are forwarded to the parent's output. The returned *exec.Cmd can be used
// to send signals (e.g. SIGHUP for config reload) via cmd.Process.Signal(syscall.SIGHUP).
// The caller must call the returned wait function, not cmd.Wait, in a goroutine and send the
// result to an exit channel. It reads all child output before it waits, so a goroutine dump
// printed just before the child exits reaches the log in full.
func Start(name string, args []string, extraEnv []string, workDir string) (*exec.Cmd, func() error, error) {
	log.Printf("Starting command: %s with args: %v", name, args)

	cmd := exec.Command(name, args...) // #nosec G204 -- wrapper exec of configured nats-server binary
	cmd.Env = append(os.Environ(), extraEnv...)
	if workDir != "" {
		cmd.Dir = workDir
	}

	// Writers, not StdoutPipe/StderrPipe: cmd.Wait then waits until the output is copied,
	// bounded by WaitDelay, even if another process still holds the child's pipes.
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	cmd.Stdout = outW
	cmd.Stderr = errW
	cmd.WaitDelay = outputWaitDelay

	var readers sync.WaitGroup
	readers.Add(2)
	go forwardLines(outR, &readers)
	go forwardLines(errR, &readers)

	if err := cmd.Start(); err != nil {
		_ = outW.Close()
		_ = errW.Close()
		readers.Wait()
		return nil, nil, err
	}

	wait := func() error {
		err := cmd.Wait()
		// cmd.Wait has copied all output into the pipes; close them so the readers finish.
		_ = outW.Close()
		_ = errW.Close()
		readers.Wait()
		return err
	}
	return cmd, wait, nil
}

// outputWaitDelay bounds how long Wait waits for child output after the child exits.
const outputWaitDelay = 5 * time.Second

// maxLogLine is the longest line logged; the rest of a longer line is dropped.
const maxLogLine = 1024 * 1024

// forwardLines logs each line read from r until EOF.
func forwardLines(r io.Reader, done *sync.WaitGroup) {
	defer done.Done()
	br := bufio.NewReader(r)
	var line []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(chunk) > 0 && len(line) < maxLogLine {
			line = append(line, chunk[:min(len(chunk), maxLogLine-len(line))]...)
		}
		if err != nil {
			if len(line) > 0 {
				log.Println(string(line))
			}
			// Drain so the writer never blocks on a reader that stopped.
			_, _ = io.Copy(io.Discard, r)
			return
		}
		if !isPrefix {
			log.Println(string(line))
			line = line[:0]
		}
	}
}
