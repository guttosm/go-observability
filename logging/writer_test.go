package logging_test

import (
	"io"
	"sync"
)

// lockedWriter serializes writes, as os.Stdout does for the JSON handler's single Write per record.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.w.Write(p)
}
