package utils

import (
	"io"
	"os"
	"sync"
	"time"
)

// maxBufferedLog is about 10,000 lines of the access log.
const maxBufferedLog = 1 << 20

// AsyncWriter collects what is written to it and passes it on every 50 ms, so
// that requests never wait for stdout. If stdout can't keep up, lines are lost.
type AsyncWriter struct {
	mu  sync.Mutex
	buf []byte
}

func (w *AsyncWriter) Write(line []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.buf)+len(line) <= maxBufferedLog {
		w.buf = append(w.buf, line...)
	}

	return len(line), nil
}

func (w *AsyncWriter) run(out io.Writer) {
	var full []byte
	for range time.Tick(50 * time.Millisecond) {
		w.mu.Lock()
		full, w.buf = w.buf, full[:0]
		w.mu.Unlock()

		if len(full) > 0 {
			_, _ = out.Write(full)
		}
	}
}

func DefaultAsyncStdout() *AsyncWriter {
	w := &AsyncWriter{}
	go w.run(os.Stdout)

	return w
}
