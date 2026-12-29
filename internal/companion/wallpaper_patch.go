package companion

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	zzzWorkshopID   = "3333357727"
	weAppID         = "431960"
	patchMarker     = "zzz-companion-media-fix"
	patchBackupName = "index.html.zzz-companion.bak"
	// Bump whenever the injected JS changes so the auto loop and the Apply
	// button refresh installs patched by older companions.
	patchVersion = 6
)

var patchStartMarker = fmt.Sprintf("<!--%s:v%d-->", patchMarker, patchVersion)

// Matches any previously injected block: v1 had no version suffix (and possibly
// stray whitespace), so an upgrade replaces the old block, never adds a second.
var shimBlockRe = regexp.MustCompile(`(?s)<!--\s*` + patchMarker + `(?::v\d+)?\s*-->\s*<script[^>]*>.*?</script>\s*`)

// shimVersionRe captures the version of any installed block; v1 had no suffix.
var shimVersionRe = regexp.MustCompile(`<!--\s*` + patchMarker + `(?::v(\d+))?\s*-->`)

// detectShimVersion: 0 = no shim, 1 = legacy block without a version suffix.
func detectShimVersion(html string) int {
	m := shimVersionRe.FindStringSubmatch(html)
	if m == nil {
		return 0
	}
	if m[1] == "" {
		return 1
	}
	v, err := strconv.Atoi(m[1])
	if err != nil || v < 1 {
		return 1
	}
	return v
}

// Waywallen/owe-web delivers MPRIS media events but never sends Wallpaper
// Engine's `mediaintegration` general property, so the TV shows
// "MEDIA INTEGRATION IS OFF" while the track below it updates normally.
// Kept exactly as it was: poll + applyGeneralProperties + hide the popup.
const mediaFixJS = `(function(){
var applied=false;
var tick=function(){
var el=document.getElementById("music-player-popup-msg");
var on=!!(el&&el.classList.contains("is-on"));
var l=window.wallpaperPropertyListener;
if(l&&typeof l.applyGeneralProperties==="function"&&(!applied||on)){
try{ l.applyGeneralProperties({mediaintegration:true}); applied=true; }catch(e){}
}
if(on){ el.classList.remove("is-on"); }
};
tick();
setInterval(tick,1000);
})();`

// owe-web forwards raw mpris:artUrl and empty palette colors; the wallpaper
// expects WE's data: URL + hex colors. Normalize both. No backticks and no
// "</script>" sequence inside: safe as a Go raw string and inline payload.
const thumbnailFixJS = `(function () {
  "use strict";
  if (window.__zzzThumbShim) return;
  window.__zzzThumbShim = true;

  var reg = window.wallpaperRegisterMediaThumbnailListener;
  if (!reg) return;

  var thumbCbs = [];
  var lastTrack = "";
  var lastThumbEv = null;
  var lastDelivered = null;
  var artCache = {}, artPending = {};

  function trackKeyOf(p) { return ((p && p.title) || "") + "" + ((p && p.artist) || ""); }

  function emitToCbs(o) {
    if (!o || o.thumbnail === lastDelivered) return;
    lastDelivered = o.thumbnail;
    for (var i = 0; i < thumbCbs.length; i++) { try { thumbCbs[i](o); } catch (e) {} }
  }

  function refreshArt() {
    var key = lastTrack || "@init";
    if (artCache[key]) { emitToCbs(artCache[key]); return; }
    if (artPending[key]) return;
    artPending[key] = true;
    var ev = lastThumbEv || {};
    var url = ev.thumbnail;
    var finish = function (o) {
      delete artPending[key];
      if (Object.keys(artCache).length > 64) artCache = {};
      artCache[key] = o;
      emitToCbs(o);
    };
    if (!url) { fromCompanion(ev, finish); return; }
    toDataUrl(url,
      function (d) { withPalette(ev, d, finish); },
      function () { fromCompanion(ev, finish); });
  }

  function palette(img) {
    var N = 64;
    var cv = document.createElement("canvas");
    cv.width = N; cv.height = N;
    var ctx = cv.getContext("2d", { willReadFrequently: true });
    ctx.drawImage(img, 0, 0, N, N);
    var px = ctx.getImageData(0, 0, N, N).data;
    var buckets = {};
    for (var i = 0; i < px.length; i += 4) {
      if (px[i + 3] < 128) continue;
      var r = px[i], g = px[i + 1], b = px[i + 2];
      var key = ((r >> 4) << 8) | ((g >> 4) << 4) | (b >> 4);
      var bk = buckets[key] || (buckets[key] = { n: 0, r: 0, g: 0, b: 0 });
      bk.n++; bk.r += r; bk.g += g; bk.b += b;
    }
    var sorted = Object.keys(buckets).map(function (k) { return buckets[k]; })
      .sort(function (a, b) { return b.n - a.n; });
    var picked = [];
    for (var s = 0; s < sorted.length && picked.length < 3; s++) {
      var t = sorted[s], avg = [t.r / t.n, t.g / t.n, t.b / t.n], ok = true;
      for (var p = 0; p < picked.length; p++)
        if (dist(avg, picked[p]) < 48) { ok = false; break; }
      if (ok) picked.push(avg);
    }
    while (picked.length < 3) picked.push(picked[picked.length - 1] || [0, 0, 0]);
    return picked;
  }

  function dist(a, b) {
    var dr = a[0] - b[0], dg = a[1] - b[1], db = a[2] - b[2];
    return Math.sqrt(dr * dr + dg * dg + db * db);
  }

  function chan(c) { c /= 255; return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4); }
  function lum(p) { return 0.2126 * chan(p[0]) + 0.7152 * chan(p[1]) + 0.0722 * chan(p[2]); }
  function contrast(a, b) {
    var la = lum(a), lb = lum(b);
    return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
  }
  function hex(p) {
    return "#" + p.map(function (c) {
      c = Math.max(0, Math.min(255, Math.round(c)));
      return (c < 16 ? "0" : "") + c.toString(16);
    }).join("").toUpperCase();
  }

  function colorsFor(pal) {
    var primary = pal[0], white = [255, 255, 255], black = [0, 0, 0];
    var text = black, best = 0;
    var cands = [pal[1], pal[2], white, black];
    for (var i = 0; i < cands.length; i++) {
      var r = contrast(cands[i], primary);
      if (r >= 4.5) { text = cands[i]; break; }
      if (r > best) { best = r; text = cands[i]; }
    }
    return {
      primaryColor: hex(primary),
      secondaryColor: hex(pal[1]),
      tertiaryColor: hex(pal[2]),
      textColor: hex(text),
      highContrastColor: contrast(white, primary) >= contrast(black, primary) ? "#FFFFFF" : "#000000"
    };
  }

  function copy(ev) { var o = {}; for (var k in ev) o[k] = ev[k]; return o; }

  function noCover(ev) {
    var o = copy(ev);
    o.thumbnail = "data:image/png;base64,";
    o.primaryColor = o.secondaryColor = o.tertiaryColor =
      o.textColor = o.highContrastColor = "#000000";
    return o;
  }

  function withPalette(ev, dataUrl, done) {
    var img = new Image();
    img.onload = function () {
      var o = copy(ev); o.thumbnail = dataUrl;
      try { var cols = colorsFor(palette(img)); for (var c in cols) o[c] = cols[c]; } catch (e) {}
      done(o);
    };
    img.onerror = function () { var o = copy(ev); o.thumbnail = dataUrl; done(o); };
    img.src = dataUrl;
  }

  function xhrBlob(url, ok, fail) {
    try {
      var x = new XMLHttpRequest();
      x.open("GET", url, true);
      x.responseType = "blob";
      x.onload = function () {
        if ((x.status === 200 || x.status === 0) && x.response && x.response.size) ok(x.response);
        else fail();
      };
      x.onerror = fail;
      x.send();
    } catch (e) { fail(); }
  }

  function viaCanvas(url, ok, fail) {
    var img = new Image();
    img.onload = function () {
      try {
        var cv = document.createElement("canvas");
        cv.width = img.naturalWidth || 64;
        cv.height = img.naturalHeight || 64;
        cv.getContext("2d").drawImage(img, 0, 0);
        ok(cv.toDataURL("image/png"));
      } catch (e) { fail(); }
    };
    img.onerror = fail;
    img.src = url;
  }

  function toDataUrl(url, done, fail) {
    if (url.indexOf("data:") === 0) { done(url); return; }
    var fromBlob = function (b) {
      var fr = new FileReader();
      fr.onload = function () { done(fr.result); };
      fr.onerror = fail;
      fr.readAsDataURL(b);
    };
    var lastResort = function () { viaCanvas(url, done, fail); };
    if (url.indexOf("file:") === 0) { xhrBlob(url, fromBlob, lastResort); return; }
    fetch(url).then(function (r) {
      if (!r.ok) throw new Error("HTTP " + r.status);
      return r.blob();
    }).then(fromBlob, function () { xhrBlob(url, fromBlob, lastResort); });
  }

  function fromCompanion(ev, finish) {
    try {
      var x = new XMLHttpRequest();
      x.open("GET", "http://127.0.0.1:8765/wallpaper/art", true);
      x.onload = function () {
        try {
          var j = JSON.parse(x.responseText);
          if (j && j.dataUrl) { withPalette(ev, j.dataUrl, finish); return; }
        } catch (e) {}
        finish(noCover(ev));
      };
      x.onerror = function () { finish(noCover(ev)); };
      x.send();
    } catch (e) { finish(noCover(ev)); }
  }

  // Track identity comes from properties: owe-web may never re-emit thumbnail
  // when the daemon's artUrl is empty or a constant /tmp path.
  var regProps = window.wallpaperRegisterMediaPropertiesListener;
  if (regProps && !window.__zzzPropsShim) {
    window.__zzzPropsShim = true;
    window.wallpaperRegisterMediaPropertiesListener = function (cb) {
      if (typeof cb !== "function") return;
      return regProps.call(window, function (p) {
        var key = trackKeyOf(p);
        if (key !== lastTrack) { lastTrack = key; lastThumbEv = null; refreshArt(); }
        try { cb(p); } catch (e) {}
      });
    };
  }

  // Single registration wrapper: collects callbacks and feeds them via emitToCbs.
  window.wallpaperRegisterMediaThumbnailListener = function (cb) {
    if (typeof cb !== "function") return;
    thumbCbs.push(cb);
    return reg.call(window, function (ev) { lastThumbEv = ev; refreshArt(); });
  };
})();`

// One injected block = both shims, one marker pair, one version.
var mediaFixShim = patchStartMarker + "\n<script>\n" + mediaFixJS + "\n" + thumbnailFixJS + "\n</script>\n"

var vdfPath = regexp.MustCompile(`"path"\s+"([^"]+)"`)

func steamLibraries() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	roots := []string{
		filepath.Join(home, ".local", "share", "Steam"),
		filepath.Join(home, ".steam", "steam"),
		filepath.Join(home, ".steam", "root"),
		filepath.Join(home, ".var", "app", "com.valvesoftware.Steam", ".local", "share", "Steam"),
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, r := range roots {
		add(r)
		body, err := os.ReadFile(filepath.Join(r, "steamapps", "libraryfolders.vdf"))
		if err != nil {
			continue
		}
		for _, m := range vdfPath.FindAllStringSubmatch(string(body), -1) {
			add(strings.ReplaceAll(m[1], `\\`, `\`))
		}
	}
	return out
}

func findWallpaperDir() string {
	for _, lib := range steamLibraries() {
		dir := filepath.Join(lib, "steamapps", "workshop", "content", weAppID, zzzWorkshopID)
		if st, err := os.Stat(filepath.Join(dir, "index.html")); err == nil && !st.IsDir() {
			return dir
		}
	}
	return ""
}

type wallpaperPatchStatus struct {
	Supported        bool   `json:"supported"`
	Dir              string `json:"dir,omitempty"`
	Patched          bool   `json:"patched"` // current version present
	Auto             bool   `json:"auto"`
	Version          int    `json:"version,omitempty"`          // bundled (target) version
	InstalledVersion int    `json:"installedVersion,omitempty"` // 0 = no shim found
	Outdated         bool   `json:"outdated,omitempty"`
	Error            string `json:"error,omitempty"`
}

func patchStateFile(dataDir string) string { return filepath.Join(dataDir, "wallpaper-patch.json") }

func patchAutoEnabled(dataDir string) bool {
	body, err := os.ReadFile(patchStateFile(dataDir))
	if err != nil {
		return true
	}
	var s struct {
		Auto *bool `json:"auto"`
	}
	if json.Unmarshal(body, &s) != nil || s.Auto == nil {
		return true
	}
	return *s.Auto
}

func setPatchAuto(dataDir string, on bool) {
	body, _ := json.Marshal(map[string]bool{"auto": on})
	_ = writeFileAtomic(patchStateFile(dataDir), append(body, '\n'))
}

func wallpaperStatus(dataDir string) wallpaperPatchStatus {
	st := wallpaperPatchStatus{Supported: runtime.GOOS != "windows", Auto: patchAutoEnabled(dataDir), Version: patchVersion}
	dir := findWallpaperDir()
	if dir == "" {
		st.Error = "workshop folder not found"
		return st
	}
	st.Dir = dir
	body, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		st.Error = err.Error()
		return st
	}
	html := string(body)
	st.InstalledVersion = detectShimVersion(html)
	// "Patched" means the CURRENT version, so a bump refreshes old installs.
	st.Patched = strings.Contains(html, patchStartMarker)
	st.Outdated = st.InstalledVersion > 0 && st.InstalledVersion != patchVersion
	return st
}

// injectShim replaces any older block in place; on a pristine file it inserts
// right after <head> (or before the first <script>): the thumbnail wrapper must
// run before the wallpaper registers its listeners. The old polling shim did
// not care about order, which is why it could live before </head>.
func injectShim(html string) string {
	if loc := shimBlockRe.FindStringIndex(html); loc != nil {
		return html[:loc[0]] + mediaFixShim + html[loc[1]:]
	}
	lower := strings.ToLower(html)
	switch {
	case strings.Contains(lower, "<head>"):
		i := strings.Index(lower, "<head>") + len("<head>")
		return html[:i] + "\n" + mediaFixShim + html[i:]
	case strings.Contains(lower, "<script"):
		i := strings.Index(lower, "<script")
		return html[:i] + mediaFixShim + "\n" + html[i:]
	default:
		return mediaFixShim + html
	}
}

var patchMu sync.Mutex

func applyWallpaperPatch(dataDir string) (wallpaperPatchStatus, error) {
	st := wallpaperStatus(dataDir)
	if st.Dir == "" {
		return st, errors.New("wallpaper folder not found; subscribe to it in Steam first")
	}
	index := filepath.Join(st.Dir, "index.html")
	body, err := os.ReadFile(index)
	if err != nil {
		return st, err
	}
	setPatchAuto(dataDir, true)
	if strings.Contains(string(body), patchStartMarker) {
		return st, nil
	}
	backup := filepath.Join(st.Dir, patchBackupName)
	if _, err := os.Stat(backup); errors.Is(err, os.ErrNotExist) {
		// Backup only pristine content; never clobber it on upgrades.
		if !shimBlockRe.Match(body) {
			if err := writeFileAtomic(backup, body); err != nil {
				return st, err
			}
		}
	}
	if err := writeFileAtomic(index, []byte(injectShim(string(body)))); err != nil {
		return st, err
	}
	patchLog.Info("media fix applied", "version", patchVersion, "path", index)
	return wallpaperStatus(dataDir), nil
}

func revertWallpaperPatch(dataDir string) (wallpaperPatchStatus, error) {
	setPatchAuto(dataDir, false)
	st := wallpaperStatus(dataDir)
	if st.Dir == "" {
		return st, nil
	}
	index := filepath.Join(st.Dir, "index.html")
	backup := filepath.Join(st.Dir, patchBackupName)
	if body, err := os.ReadFile(backup); err == nil {
		if err := writeFileAtomic(index, body); err != nil {
			return st, err
		}
		_ = os.Remove(backup)
		patchLog.Info("media fix reverted", "path", index)
		return wallpaperStatus(dataDir), nil
	}
	body, err := os.ReadFile(index)
	if err != nil {
		return st, err
	}
	if err := writeFileAtomic(index, []byte(shimBlockRe.ReplaceAllString(string(body), ""))); err != nil {
		return st, err
	}
	patchLog.Info("media fix reverted", "path", index)
	return wallpaperStatus(dataDir), nil
}

// wallpaperPatchLoop re-applies the shim after Steam updates the wallpaper
// and after shim version bumps.
func wallpaperPatchLoop(dataDir string, quit <-chan struct{}) {
	if runtime.GOOS == "windows" {
		return
	}
	check := func() {
		patchMu.Lock()
		defer patchMu.Unlock()
		if !patchAutoEnabled(dataDir) {
			return
		}
		st := wallpaperStatus(dataDir)
		if st.Dir == "" || st.Patched {
			return
		}
		if _, err := applyWallpaperPatch(dataDir); err != nil {
			patchLog.Warn("media fix re-apply failed", "err", err)
		}
	}
	check()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			check()
		case <-quit:
			return
		}
	}
}

func (s *APIServer) wallpaperPatchStatus(w http.ResponseWriter, _ *http.Request) {
	patchMu.Lock()
	defer patchMu.Unlock()
	writeJSON(w, http.StatusOK, wallpaperStatus(s.dataDir))
}

func (s *APIServer) wallpaperPatchAction(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	patchMu.Lock()
	defer patchMu.Unlock()
	var st wallpaperPatchStatus
	var err error
	switch body.Action {
	case "apply":
		st, err = applyWallpaperPatch(s.dataDir)
	case "revert":
		st, err = revertWallpaperPatch(s.dataDir)
	default:
		writeError(w, http.StatusBadRequest, "unknown action")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}
