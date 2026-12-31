package logger

import (
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

var (
	mu     sync.Mutex
	output io.Writer = os.Stderr
	debug  atomic.Bool
)

// Level is how much the log shows.
type Level int

const (
	LevelInfo Level = iota
	LevelDebug
)

// SetLevel sets what the log shows: info and above, or also debug.
func SetLevel(level Level) {
	debug.Store(level == LevelDebug)
}

// DebugEnabled reports whether debug lines are shown, so that a caller can keep
// the work of preparing their arguments out of a quiet log.
func DebugEnabled() bool {
	return debug.Load()
}

func Debug(component, format string, args ...any) {
	if !debug.Load() {
		return
	}
	emit("DEBUG", component, format, args...)
}

const (
	Node      = "node"
	Chain     = "chain"
	Sync      = "sync"
	API       = "api"
	Validator = "validator"
	Gossip    = "gossip"
	Network   = "network"
)

func timestamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func Info(component, format string, args ...any) {
	emit("INFO", component, format, args...)
}

func Warn(component, format string, args ...any) {
	emit("WARN", component, format, args...)
}

func Error(component, format string, args ...any) {
	emit("ERROR", component, format, args...)
}

func SetOutput(w io.Writer) {
	mu.Lock()
	defer mu.Unlock()
	output = w
}

func emit(level, component, format string, args ...any) {
	mu.Lock()
	defer mu.Unlock()

	if output == nil {
		return
	}
	fmt.Fprintf(output, "%s %s [%s] %s\n", timestamp(), level, component, fmt.Sprintf(format, args...))
}
