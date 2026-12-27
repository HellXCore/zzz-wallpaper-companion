//go:build linux

package companion

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/Garruvex/zzz-wallpaper-companion/linuxres"
)

func setLaunchOnStartup(on bool) error {
	cfg, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	path := filepath.Join(cfg, "autostart", "zzz-wallpaper-companion.desktop")
	if !on {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, linuxres.DesktopFile, 0o644)
}
