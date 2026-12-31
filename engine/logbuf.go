package main

import (
	"fmt"
	"sync"
	"time"
)

const logCapacity = 300

// LogBuf is a small thread-safe ring buffer of human readable log lines.
type LogBuf struct {
	mu    sync.Mutex
	lines []string
	max   int
}

func newLogBuf(max int) *LogBuf {
	if max <= 0 {
		max = logCapacity
	}
	return &LogBuf{max: max}
}

// Add appends a formatted log line with a local timestamp.
func (l *LogBuf) Add(format string, args ...any) {
	line := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(format, args...)
	l.mu.Lock()
	l.lines = append(l.lines, line)
	if len(l.lines) > l.max {
		l.lines = l.lines[len(l.lines)-l.max:]
	}
	l.mu.Unlock()
}

// Lines returns a copy of all buffered lines.
func (l *LogBuf) Lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.lines))
	copy(out, l.lines)
	return out
}
