package exec

import (
	"bytes"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
)

// syncBuffer is a bytes.Buffer safe for the two output goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A child that writes a lot and exits at once must have all of its output logged
// by the time wait returns, like a goroutine dump printed on SIGQUIT.
func TestStart_waitLogsAllOutput(t *testing.T) {
	var out syncBuffer
	log.SetOutput(&out)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(log.LstdFlags) })

	const lines = 20000
	_, wait, err := Start("sh", []string{"-c", "seq 1 20000 >&2; echo last-line; exit 2"}, nil, "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := wait(); err == nil {
		t.Fatal("wait() = nil, want the exit status 2 error")
	}
	got := out.String()
	if !strings.Contains(got, "\n20000\n") {
		t.Fatalf("last stderr line missing; logged %d lines", strings.Count(got, "\n"))
	}
	if !strings.Contains(got, "last-line") {
		t.Fatal("last stdout line missing")
	}
	if n := strings.Count(got, "\n"); n < lines+1 {
		t.Fatalf("logged %d lines, want at least %d", n, lines+1)
	}
}
