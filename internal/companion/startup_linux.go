//go:build linux

package companion

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Garruvex/zzz-wallpaper-companion/linuxres"
)

func setLaunchOnStartup(on bool) error {
	cfg, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	path := filepath.Join(cfg, "autostart", "zzz-wallpaper-extension.desktop")
	if !on {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	desktop := strings.ReplaceAll(string(linuxres.DesktopFile), "@BIN@", exe)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(desktop), 0o644)
}
