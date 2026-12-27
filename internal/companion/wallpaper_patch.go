package companion

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	zzzWorkshopID   = "3333357727"
	weAppID         = "431960"
	patchMarker     = "zzz-companion-media-fix"
	patchBackupName = "index.html.zzz-companion.bak"
)

// Waywallen/owe-web delivers MPRIS media events but never sends Wallpaper
// Engine's `mediaintegration` general property, so the TV shows
// "MEDIA INTEGRATION IS OFF" while the track below it updates normally.
const mediaFixShim = `<!-- ` + patchMarker + ` -->
<script>
(function(){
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
})();
</script>
`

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
	Supported bool   `json:"supported"`
	Dir       string `json:"dir,omitempty"`
	Patched   bool   `json:"patched"`
	Auto      bool   `json:"auto"`
	Error     string `json:"error,omitempty"`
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
	st := wallpaperPatchStatus{Supported: runtime.GOOS != "windows", Auto: patchAutoEnabled(dataDir)}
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
	st.Patched = strings.Contains(string(body), patchMarker)
	return st
}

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
	if strings.Contains(string(body), patchMarker) {
		return st, nil
	}
	backup := filepath.Join(st.Dir, patchBackupName)
	if _, err := os.Stat(backup); errors.Is(err, os.ErrNotExist) {
		if err := writeFileAtomic(backup, body); err != nil {
			return st, err
		}
	}
	html := string(body)
	lower := strings.ToLower(html)
	var out string
	switch {
	case strings.Contains(lower, "</head>"):
		i := strings.Index(lower, "</head>")
		out = html[:i] + mediaFixShim + html[i:]
	case strings.Contains(lower, "<head>"):
		i := strings.Index(lower, "<head>") + len("<head>")
		out = html[:i] + mediaFixShim + html[i:]
	default:
		out = mediaFixShim + html
	}
	if err := writeFileAtomic(index, []byte(out)); err != nil {
		return st, err
	}
	log.Printf("wallpaper media fix applied: %s", index)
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
		return wallpaperStatus(dataDir), nil
	}
	body, err := os.ReadFile(index)
	if err != nil {
		return st, err
	}
	re := regexp.MustCompile(`(?s)<!-- ` + patchMarker + ` -->\s*<script>.*?</script>\s*`)
	if err := writeFileAtomic(index, []byte(re.ReplaceAllString(string(body), ""))); err != nil {
		return st, err
	}
	return wallpaperStatus(dataDir), nil
}

// wallpaperPatchLoop re-applies the shim after Steam updates the wallpaper.
func wallpaperPatchLoop(dataDir string, quit <-chan struct{}) {
	if runtime.GOOS == "windows" {
		return
	}
	check := func() {
		if !patchAutoEnabled(dataDir) {
			return
		}
		st := wallpaperStatus(dataDir)
		if st.Dir == "" || st.Patched {
			return
		}
		if _, err := applyWallpaperPatch(dataDir); err != nil {
			log.Printf("wallpaper media fix: %v", err)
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
