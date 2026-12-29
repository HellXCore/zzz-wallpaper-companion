package companion

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	logMaxBytes = 5 << 20 // rotate companion.log at 5 MiB
	logBackups  = 2       // keep companion.log.1 and .2
	logRingSize = 1000    // entries kept for the /logs page
)

// ---- ring buffer + live subscribers (feeds /ui/logs/stream) ----

type logAttr struct {
	K string `json:"k"`
	V string `json:"v"`
}

type logEntry struct {
	Seq   uint64    `json:"seq"`
	Time  time.Time `json:"time"`
	Level string    `json:"level"`
	Comp  string    `json:"component"`
	Msg   string    `json:"msg"`
	Attrs []logAttr `json:"attrs,omitempty"`
}

type logHub struct {
	mu   sync.Mutex
	seq  uint64
	ring []logEntry
	subs map[chan logEntry]struct{}
}

var logs = newLogHub()

func newLogHub() *logHub { return &logHub{subs: make(map[chan logEntry]struct{})} }

func (h *logHub) add(e logEntry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	e.Seq = h.seq
	h.ring = append(h.ring, e)
	if len(h.ring) > logRingSize {
		h.ring = h.ring[len(h.ring)-logRingSize:]
	}
	for ch := range h.subs {
		select {
		case ch <- e:
		default: // a slow page must never block logging
		}
	}
}

func (h *logHub) snapshot() []logEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]logEntry(nil), h.ring...)
}

func (h *logHub) subscribe() (<-chan logEntry, func()) {
	ch := make(chan logEntry, 64)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() { h.mu.Lock(); delete(h.subs, ch); h.mu.Unlock() }
}

// ---- rotation ----

type rotateWriter struct {
	mu   sync.Mutex
	path string
	max  int64
	keep int
	f    *os.File
	size int64
}

func openRotateWriter(path string, max int64, keep int) (*rotateWriter, error) {
	w := &rotateWriter{path: path, max: max, keep: keep}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	w.f = f
	if st, err := f.Stat(); err == nil {
		w.size = st.Size()
	}
	if w.size >= max {
		if err := w.rotate(); err != nil {
			return nil, err
		}
	}
	return w, nil
}

func (w *rotateWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.size+int64(len(p)) > w.max {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotateWriter) rotate() error {
	if w.f != nil {
		_ = w.f.Close()
	}
	for i := w.keep - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", w.path, i), fmt.Sprintf("%s.%d", w.path, i+1))
	}
	if w.keep > 0 {
		_ = os.Rename(w.path, w.path+".1")
	} else {
		_ = os.Remove(w.path)
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w.f, w.size = f, 0
	return nil
}

func (w *rotateWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f != nil {
		return w.f.Close()
	}
	return nil
}

// ---- the handler: aligned plain text to file, optional ANSI to console ----

type prettyHandler struct {
	w       *rotateWriter
	hub     *logHub
	console io.Writer // non-nil only when stderr is a terminal (dev builds)
	color   bool
	level   slog.Leveler
	mu      *sync.Mutex
	attrs   []slog.Attr
	group   string
}

func (h *prettyHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level.Level() }

func (h *prettyHandler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(append([]slog.Attr(nil), h.attrs...), as...)
	return &c
}

func (h *prettyHandler) WithGroup(name string) slog.Handler {
	c := *h
	if c.group != "" {
		c.group += "." + name
	} else {
		c.group = name
	}
	return &c
}

func levelName(l slog.Level) string {
	switch {
	case l < slog.LevelInfo:
		return "DEBUG"
	case l < slog.LevelWarn:
		return "INFO"
	case l < slog.LevelError:
		return "WARN"
	default:
		return "ERROR"
	}
}

func levelColor(l slog.Level) string {
	switch {
	case l < slog.LevelInfo:
		return "\x1b[90m"
	case l < slog.LevelWarn:
		return "\x1b[32m"
	case l < slog.LevelError:
		return "\x1b[33m"
	default:
		return "\x1b[31m"
	}
}

func quoteAttr(v string) string {
	if v == "" || strings.ContainsAny(v, " =\"") {
		return strconv.Quote(v)
	}
	return v
}

func (h *prettyHandler) Handle(_ context.Context, r slog.Record) error {
	comp := "app"
	var attrs []logAttr
	collect := func(a slog.Attr) {
		a.Value = a.Value.Resolve()
		if a.Equal(slog.Attr{}) {
			return
		}
		key := a.Key
		if h.group != "" {
			key = h.group + "." + key
		}
		if key == "component" {
			comp = a.Value.String()
			return
		}
		attrs = append(attrs, logAttr{K: key, V: a.Value.String()})
	}
	for _, a := range h.attrs {
		collect(a)
	}
	r.Attrs(func(a slog.Attr) bool { collect(a); return true })

	lvl := levelName(r.Level)
	head := r.Time.Format("2006-01-02 15:04:05") + " "
	pad := strings.Repeat(" ", 5-len(lvl))
	var tail strings.Builder
	fmt.Fprintf(&tail, " %-8s %s", comp, r.Message)
	for _, a := range attrs {
		fmt.Fprintf(&tail, " %s=%s", a.K, quoteAttr(a.V))
	}
	line := head + lvl + pad + tail.String() + "\n"

	h.mu.Lock()
	_, err := io.WriteString(h.w, line)
	h.mu.Unlock()
	if h.console != nil {
		out := line
		if h.color {
			out = head + levelColor(r.Level) + lvl + "\x1b[0m" + pad + tail.String() + "\n"
		}
		_, _ = io.WriteString(h.console, out)
	}
	if h.hub != nil {
		h.hub.add(logEntry{Time: r.Time, Level: lvl, Comp: comp, Msg: r.Message, Attrs: attrs})
	}
	return err
}

// ---- component loggers: resolve slog.Default() at call time, so package
// vars are safe before Run() installs the handler ----

type clog string

func (c clog) log(l slog.Level, msg string, args ...any) {
	slog.Default().Log(context.Background(), l, msg, append([]any{"component", string(c)}, args...)...)
}
func (c clog) Debug(msg string, args ...any) { c.log(slog.LevelDebug, msg, args...) }
func (c clog) Info(msg string, args ...any)  { c.log(slog.LevelInfo, msg, args...) }
func (c clog) Warn(msg string, args ...any)  { c.log(slog.LevelWarn, msg, args...) }
func (c clog) Error(msg string, args ...any) { c.log(slog.LevelError, msg, args...) }

var (
	appLog    = clog("app")
	serverLog = clog("server")
	ytdlpLog  = clog("ytdlp")
	ffmpegLog = clog("ffmpeg")
	patchLog  = clog("patch")
	trayLog   = clog("tray")
	updateLog = clog("updater")
)

func logLevelFromEnv() slog.Level {
	switch strings.ToLower(os.Getenv("ZZZ_COMPANION_LOG_LEVEL")) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func setupLogging(dataDir string) (*rotateWriter, error) {
	w, err := openRotateWriter(filepath.Join(dataDir, "companion.log"), logMaxBytes, logBackups)
	if err != nil {
		return nil, err
	}
	var console io.Writer
	if runtime.GOOS != "windows" {
		if fi, err := os.Stderr.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
			console = os.Stderr
		}
	}
	slog.SetDefault(slog.New(&prettyHandler{
		w: w, hub: logs, console: console, color: console != nil,
		level: logLevelFromEnv(), mu: &sync.Mutex{},
	}))
	// Legacy log.Printf call sites keep working: they arrive as INFO/app
	// until migrated, so nothing breaks mid-refactor.
	slog.SetLogLoggerLevel(slog.LevelInfo)
	return w, nil
}
