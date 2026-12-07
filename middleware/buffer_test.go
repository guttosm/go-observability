package middleware_test

import (
	"bytes"
	"sync"
)

// lockedBuffer lets concurrent handlers write records to one buffer.
type lockedBuffer struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.b.Write(p)
}
