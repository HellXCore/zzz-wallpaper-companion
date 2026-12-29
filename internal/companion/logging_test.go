package companion

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestPrettyHandlerFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.log")
	w, err := openRotateWriter(path, 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	hub := newLogHub()
	l := slog.New(&prettyHandler{w: w, hub: hub, level: slog.LevelInfo, mu: &sync.Mutex{}})
	l.Info("media fix applied", "component", "patch", "version", 6, "path", "/mnt/Steam Library/index.html")
	body, _ := os.ReadFile(path)
	line := string(body)
	for _, want := range []string{"INFO ", "patch", "media fix applied", "version=6", `path="/mnt/Steam Library/index.html"`} {
		if !strings.Contains(line, want) {
			t.Errorf("line %q missing %q", line, want)
		}
	}
	if snap := hub.snapshot(); len(snap) != 1 || snap[0].Comp != "patch" || snap[0].Seq != 1 {
		t.Fatalf("hub snapshot: %+v", snap)
	}
}

func TestHubRingCapAndSubscribe(t *testing.T) {
	h := newLogHub()
	ch, cancel := h.subscribe()
	defer cancel()
	for i := 0; i < logRingSize+10; i++ {
		h.add(logEntry{Msg: "x"})
	}
	if got := len(h.snapshot()); got != logRingSize {
		t.Fatalf("ring = %d, want %d", got, logRingSize)
	}
	select {
	case e := <-ch:
		if e.Seq == 0 {
			t.Fatal("entry without seq")
		}
	default:
		t.Fatal("subscriber got nothing")
	}
}

func TestRotateWriterKeepsBackups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.log")
	w, err := openRotateWriter(path, 64, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for i := 0; i < 10; i++ {
		if _, err := io.WriteString(w, strings.Repeat("a", 40)+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{path, path + ".1", path + ".2"} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
}
