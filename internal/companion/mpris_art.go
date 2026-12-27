package companion

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var mprisArtRe = regexp.MustCompile(`"mpris:artUrl"\s+s\s+"([^"]*)"`)

func mprisPlayers() []string {
	out, err := exec.Command("busctl", "--user", "list", "--no-legend").Output()
	if err != nil {
		return nil
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && strings.HasPrefix(f[0], "org.mpris.MediaPlayer2.") {
			names = append(names, f[0])
		}
	}
	return names
}

func mprisProp(name, prop string) string {
	out, err := exec.Command("busctl", "--user", "get-property", name,
		"/org/mpris/MediaPlayer2", "org.mpris.MediaPlayer2.Player", prop).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// Prefer a Playing player that actually exposes artwork; firefox's native
// MPRIS instance often has none while plasma-browser-integration does.
func mprisArtURL() string {
	fallback := ""
	for _, name := range mprisPlayers() {
		m := mprisArtRe.FindStringSubmatch(mprisProp(name, "Metadata"))
		if m == nil || m[1] == "" {
			continue
		}
		if strings.Contains(mprisProp(name, "PlaybackStatus"), `"Playing"`) {
			return m[1]
		}
		if fallback == "" {
			fallback = m[1]
		}
	}
	return fallback
}

func artMIME(path string) string {
	switch {
	case strings.HasSuffix(path, ".png"):
		return "image/png"
	case strings.HasSuffix(path, ".webp"):
		return "image/webp"
	case strings.HasSuffix(path, ".gif"):
		return "image/gif"
	default:
		return "image/jpeg"
	}
}

func mprisArtDataURL() (string, error) {
	art := mprisArtURL()
	if art == "" {
		return "", fmt.Errorf("no MPRIS artwork available")
	}
	var body []byte
	var mime string
	switch {
	case strings.HasPrefix(art, "file://"):
		p, err := url.PathUnescape(strings.TrimPrefix(art, "file://"))
		if err != nil {
			return "", err
		}
		body, err = os.ReadFile(p)
		if err != nil {
			return "", err
		}
		mime = artMIME(p)
	case strings.HasPrefix(art, "https://"), strings.HasPrefix(art, "http://"):
		c := &http.Client{Timeout: 5 * time.Second}
		r, err := c.Get(art)
		if err != nil {
			return "", err
		}
		defer r.Body.Close()
		body, err = io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if err != nil {
			return "", err
		}
		mime = r.Header.Get("Content-Type")
		if mime == "" {
			mime = artMIME(art)
		}
	default:
		return "", fmt.Errorf("unsupported artUrl scheme")
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(body), nil
}

func (s *APIServer) wallpaperArt(w http.ResponseWriter, _ *http.Request) {
	data, err := mprisArtDataURL()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dataUrl": data})
}
