package companion

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const nightlyBaseURL = "https://github.com/yt-dlp/yt-dlp-nightly-builds/releases/latest/download"
const stableBaseURL = "https://github.com/yt-dlp/yt-dlp/releases/latest/download"

// yt-dlp is about 18 MB, which takes several minutes on a slow connection, so
// the download is bounded by stalls rather than by a fixed total duration.
const (
	ytDLPInstallTimeout  = 30 * time.Minute
	ytDLPChecksumTimeout = 30 * time.Second
	resolveAttempts      = 2
)

var downloadStallTimeout = 60 * time.Second

var (
	errYTDLPInstalling = errors.New("yt-dlp is still downloading; YouTube will be available when it finishes")
	errYTDLPUpdating   = errors.New("yt-dlp update is already running")
	errDownloadStalled = errors.New("yt-dlp download stalled")
)

type Resolver struct {
	mu             sync.Mutex
	path           string
	httpClient     *http.Client
	downloadClient *http.Client
	settings       *ConfigStore
	installing     atomic.Bool
	updating       atomic.Bool // serializes Update; the old mu no longer does
	baseURL        string
}

type resolvedMedia struct {
	VideoURL    string  `json:"videoUrl"`
	AudioURL    string  `json:"audioUrl"`
	VideoFormat string  `json:"videoFormatId"`
	AudioFormat string  `json:"audioFormatId"`
	Extension   string  `json:"extension"`
	Width       int     `json:"width,omitempty"`
	Height      int     `json:"height,omitempty"`
	VideoCodec  string  `json:"videoCodec,omitempty"`
	AudioCodec  string  `json:"audioCodec,omitempty"`
	Title       string  `json:"title,omitempty"`
	Track       string  `json:"track,omitempty"`
	Artist      string  `json:"artist,omitempty"`
	Album       string  `json:"album,omitempty"`
	Duration    float64 `json:"duration,omitempty"`
	IsLive      bool    `json:"isLive"`
	Muxed       bool    `json:"muxed"`
	ExpiresAt   int64   `json:"expiresAt,omitempty"`
}

type playlistItem struct {
	ID       string `json:"id"`
	Title    string `json:"title,omitempty"`
	Duration int    `json:"duration,omitempty"`
}

type ytFormat struct {
	URL      string `json:"url"`
	FormatID string `json:"format_id"`
	VCodec   string `json:"vcodec"`
	ACodec   string `json:"acodec"`
	Ext      string `json:"ext"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

type ytOutput struct {
	ID               string     `json:"id"`
	Title            string     `json:"title"`
	Track            string     `json:"track"`
	Artist           string     `json:"artist"`
	Album            string     `json:"album"`
	Creator          string     `json:"creator"`
	Uploader         string     `json:"uploader"`
	Duration         float64    `json:"duration"`
	IsLive           bool       `json:"is_live"`
	URL              string     `json:"url"`
	FormatID         string     `json:"format_id"`
	Ext              string     `json:"ext"`
	VCodec           string     `json:"vcodec"`
	ACodec           string     `json:"acodec"`
	Width            int        `json:"width"`
	Height           int        `json:"height"`
	RequestedFormats []ytFormat `json:"requested_formats"`
	Entries          []ytOutput `json:"entries"`
}

func ytdlpBinaryName() string {
	if runtime.GOOS == "windows" {
		return "yt-dlp.exe"
	}
	return "yt-dlp"
}

func ytdlpAssetName() string {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "windows/arm64":
		return "yt-dlp_arm64.exe"
	case "linux/amd64":
		return "yt-dlp_linux"
	case "linux/arm64":
		return "yt-dlp_linux_aarch64"
	default:
		return "yt-dlp.exe"
	}
}

func resolvedMusicMetadata(metadata ytOutput) (track, artist string) {
	track = strings.TrimSpace(metadata.Track)
	if track == "" {
		track = strings.TrimSpace(metadata.Title)
	}
	artist = strings.TrimSpace(metadata.Artist)
	if artist == "" {
		artist = strings.TrimSpace(metadata.Creator)
	}
	if artist == "" {
		artist = strings.TrimSpace(metadata.Uploader)
	}
	return track, artist
}

func newResolver(dataDir string, settings *ConfigStore) *Resolver {
	return &Resolver{
		path:           filepath.Join(dataDir, ytdlpBinaryName()),
		httpClient:     &http.Client{Timeout: 2 * time.Minute},
		downloadClient: newDownloadClient(),
		settings:       settings,
	}
}

func newDownloadClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: transport}
}

func (r *Resolver) Ensure(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ensureLocked(ctx)
}

func (r *Resolver) ensureLocked(ctx context.Context) error {
	if _, err := os.Stat(r.path); err == nil {
		cmd := exec.CommandContext(ctx, r.path, "--version")
		hideCommandWindow(cmd)
		if err := cmd.Run(); err == nil {
			return nil
		}
		// A cancelled request kills the version check; that says nothing
		// about the binary, so only a check that ran to completion removes it.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_ = os.Remove(r.path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return r.download(ctx)
}

// transientYTDLP whitelists network-shaped failures. Bot checks, unavailable
// or private videos never match, so they are reported on the first attempt.
func transientYTDLP(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	for _, s := range []string{
		"timed out", "try again later", "http error 5", "unable to download",
		"connection reset", "temporary failure", "network is unreachable",
		"incomplete read", "unexpected eof",
	} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// runWithRetry gives transient upstream failures one more attempt while the
// request context is alive. The lock is released between attempts, so a
// staged update can swap in mid-retry.
func (r *Resolver) runWithRetry(ctx context.Context, args ...string) ([]byte, error) {
	var lastErr error
	for attempt := 1; attempt <= resolveAttempts; attempt++ {
		output, err := r.run(ctx, args...)
		if err == nil {
			return output, nil
		}
		lastErr = err
		if ctx.Err() != nil || attempt == resolveAttempts || !transientYTDLP(err) {
			break
		}
		ytdlpLog.Warn("transient failure, retrying", "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(attempt) * time.Second):
		}
	}
	return nil, lastErr
}

// requireReady never downloads on a request's short deadline: a missing
// binary starts a background install and the request fails fast instead.
func (r *Resolver) requireReady() error {
	if r.Ready() {
		return nil
	}
	r.installInBackground()
	return errYTDLPInstalling
}

func (r *Resolver) installInBackground() {
	if !r.installing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer r.installing.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), ytDLPInstallTimeout)
		defer cancel()
		if err := r.Ensure(ctx); err != nil {
			ytdlpLog.Error("yt-dlp install failed", "err", err)
			return
		}
		ytdlpLog.Info("yt-dlp installed")
	}()
}

func (r *Resolver) Ready() bool {
	_, err := os.Stat(r.path)
	return err == nil
}

// Update refreshes yt-dlp without blocking resolves: the download and the
// self-update run on a staged copy next to the live binary; r.mu is held
// only for the final swap, so a resolve never queues behind a download.
func (r *Resolver) Update(ctx context.Context) error {
	if !r.updating.CompareAndSwap(false, true) {
		return errYTDLPUpdating
	}
	defer r.updating.Store(false)
	if !r.Ready() {
		// First install: resolves fail fast with errYTDLPInstalling meanwhile.
		return r.Ensure(ctx)
	}
	dir := filepath.Dir(r.path)
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "ytdlp-update-*")); len(leftovers) > 0 {
		for _, p := range leftovers {
			_ = os.RemoveAll(p) // staging left behind by a crash or an AV lock
		}
	}
	stageDir, err := os.MkdirTemp(dir, "ytdlp-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)
	staged := filepath.Join(stageDir, ytdlpBinaryName())
	if err := copyExecutable(r.path, staged); err != nil {
		return err
	}
	channel := r.settings.Get().UpdateChannel
	cmd := exec.CommandContext(ctx, staged, "--update-to", channel)
	hideCommandWindow(cmd)
	cmd.Dir = stageDir // yt-dlp updates the copy in place; the live file is untouched
	if output, err := cmd.CombinedOutput(); err != nil {
		// The live binary may be too broken to self-update; fetch a fresh
		// release into staging instead of repairing under the lock.
		if dlErr := r.downloadTo(ctx, staged); dlErr != nil {
			return fmt.Errorf("yt-dlp update failed: %w: %s", err, strings.TrimSpace(string(output)))
		}
	}
	versionCheck := exec.CommandContext(ctx, staged, "--version")
	hideCommandWindow(versionCheck)
	if err := versionCheck.Run(); err != nil {
		return fmt.Errorf("updated yt-dlp failed its version check: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.swapIn(staged); err != nil {
		return err
	}
	ytdlpLog.Info("yt-dlp updated", "channel", channel)
	return nil
}

// swapIn runs under r.mu, so no resolve is executing the live binary.
// Windows cannot replace a running exe, hence the .old dance with rollback.
func (r *Resolver) swapIn(staged string) error {
	if runtime.GOOS == "windows" {
		old := r.path + ".old"
		_ = os.Remove(old)
		if err := os.Rename(r.path, old); err != nil {
			return err
		}
		if err := os.Rename(staged, r.path); err != nil {
			_ = os.Rename(old, r.path)
			return err
		}
		_ = os.Remove(old) // best effort; antivirus may still hold it
		return nil
	}
	return os.Rename(staged, r.path) // staging lives in the same dir: same filesystem
}

func (r *Resolver) downloadTo(ctx context.Context, dest string) error {
	baseURL := nightlyBaseURL
	if r.settings.Get().UpdateChannel == "stable" {
		baseURL = stableBaseURL
	}
	if r.baseURL != "" {
		baseURL = r.baseURL
	}
	asset := ytdlpAssetName()

	checksumContext, cancelChecksum := context.WithTimeout(ctx, ytDLPChecksumTimeout)
	expected, err := r.fetchChecksum(checksumContext, baseURL+"/SHA2-256SUMS", asset)
	cancelChecksum()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := time.AfterFunc(downloadStallTimeout, func() { cancel(errDownloadStalled) })
	defer stall.Stop()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/"+asset, nil)
	if err != nil {
		return err
	}
	response, err := r.downloadClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("yt-dlp download returned HTTP %d", response.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".download"
	file, err := os.Create(tmp)
	if err != nil {
		return err
	}
	hash := sha256.New()
	body := &progressReader{Reader: response.Body, progress: func() { stall.Reset(downloadStallTimeout) }}
	_, copyErr := io.Copy(io.MultiWriter(file, hash), body)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		if cause := context.Cause(ctx); errors.Is(cause, errDownloadStalled) {
			return cause
		}
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if !strings.EqualFold(actual, expected) {
		_ = os.Remove(tmp)
		return fmt.Errorf("yt-dlp checksum mismatch: expected %s, got %s", expected, actual)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmp, 0o755); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	return os.Rename(tmp, dest)
}

func (r *Resolver) download(ctx context.Context) error { return r.downloadTo(ctx, r.path) }

type progressReader struct {
	io.Reader
	progress func()
}

func (p *progressReader) Read(buffer []byte) (int, error) {
	n, err := p.Reader.Read(buffer)
	if n > 0 {
		p.progress()
	}
	return n, err
}

func (r *Resolver) fetchChecksum(ctx context.Context, url, asset string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	response, err := r.downloadClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checksum download returned HTTP %d", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && strings.TrimPrefix(fields[len(fields)-1], "*") == asset {
			return fields[0], nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("checksum list read: %w", err)
	}
	return "", fmt.Errorf("no checksum published for %s", asset)
}

func (r *Resolver) Resolve(ctx context.Context, id string, hlsCompatibilityMode bool) (resolvedMedia, error) {
	if err := r.requireReady(); err != nil {
		return resolvedMedia{}, err
	}
	height := r.settings.Get().MaxHeight
	format := fmt.Sprintf("bv[ext=webm][vcodec^=vp9][height<=%d]+ba[ext=webm][acodec^=opus]/best[height<=%d]", height, height)
	if hlsCompatibilityMode {
		// Itag 269 is video-only baseline H.264. Wallpaper Engine's Chromium
		// build does not expose an AAC SourceBuffer, so muxed HLS formats fail
		// even when their video track is compatible.
		format = "269/best[protocol=m3u8][acodec=none][height<=144]"
	}
	output, err := r.runWithRetry(ctx, "--no-playlist", "--no-warnings", "--socket-timeout", "15", "--extractor-retries", "2", "--dump-single-json", "--format", format, "https://www.youtube.com/watch?v="+id)
	if err != nil {
		return resolvedMedia{}, err
	}
	var metadata ytOutput
	if err := json.Unmarshal(output, &metadata); err != nil {
		return resolvedMedia{}, err
	}
	var video, audio *ytFormat
	track, artist := resolvedMusicMetadata(metadata)
	for i := range metadata.RequestedFormats {
		item := &metadata.RequestedFormats[i]
		if video == nil && item.VCodec != "" && item.VCodec != "none" {
			video = item
		}
		if audio == nil && item.ACodec != "" && item.ACodec != "none" {
			audio = item
		}
	}
	if video != nil && audio != nil && video.URL != "" && audio.URL != "" {
		return resolvedMedia{VideoURL: video.URL, AudioURL: audio.URL, VideoFormat: video.FormatID, AudioFormat: audio.FormatID, Extension: "webm", Width: video.Width, Height: video.Height, VideoCodec: video.VCodec, AudioCodec: audio.ACodec, Title: metadata.Title, Track: track, Artist: artist, Album: metadata.Album, Duration: metadata.Duration, IsLive: metadata.IsLive, ExpiresAt: streamExpiry(video.URL, audio.URL)}, nil
	}
	if metadata.URL == "" || metadata.VCodec == "" || metadata.VCodec == "none" {
		return resolvedMedia{}, errors.New("no browser-playable stream was found")
	}
	return resolvedMedia{VideoURL: metadata.URL, VideoFormat: metadata.FormatID, Extension: metadata.Ext, Width: metadata.Width, Height: metadata.Height, VideoCodec: metadata.VCodec, AudioCodec: metadata.ACodec, Title: metadata.Title, Track: track, Artist: artist, Album: metadata.Album, Duration: metadata.Duration, IsLive: metadata.IsLive, Muxed: true, ExpiresAt: streamExpiry(metadata.URL)}, nil
}

func streamExpiry(urls ...string) int64 {
	var earliest int64
	for _, raw := range urls {
		parsed, err := url.Parse(raw)
		if err != nil {
			continue
		}
		candidates := []string{parsed.Query().Get("expire")}
		parts := strings.Split(strings.Trim(parsed.EscapedPath(), "/"), "/")
		for index := 0; index+1 < len(parts); index++ {
			if parts[index] == "expire" {
				candidates = append(candidates, parts[index+1])
			}
		}
		for _, candidate := range candidates {
			expires, err := strconv.ParseInt(candidate, 10, 64)
			if err == nil && expires > 0 && (earliest == 0 || expires < earliest) {
				earliest = expires
			}
		}
	}
	return earliest
}

func (r *Resolver) Playlist(ctx context.Context, id string) ([]playlistItem, error) {
	if err := r.requireReady(); err != nil {
		return nil, err
	}
	output, err := r.runWithRetry(ctx, "--flat-playlist", "--dump-single-json", "--playlist-end", "500", "https://www.youtube.com/playlist?list="+id)
	if err != nil {
		return nil, err
	}
	var metadata ytOutput
	if err := json.Unmarshal(output, &metadata); err != nil {
		return nil, err
	}
	items := make([]playlistItem, 0, len(metadata.Entries))
	for _, entry := range metadata.Entries {
		if validYouTubeID(entry.ID) {
			items = append(items, playlistItem{ID: entry.ID, Title: entry.Title, Duration: int(entry.Duration)})
		}
	}
	return items, nil
}

func (r *Resolver) run(ctx context.Context, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cmd := exec.CommandContext(ctx, r.path, args...)
	hideCommandWindow(cmd)
	cmd.Dir = filepath.Dir(r.path)
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("yt-dlp failed: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, err
	}
	return output, nil
}
