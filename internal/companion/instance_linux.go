//go:build linux

package companion

import (
	"os"
	"path/filepath"
	"syscall"
)

func acquireSingleInstance() (func(), bool, error) {
	dir, err := appDataDir()
	if err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "companion.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		// Already running: behave like the menu shortcut — open settings.
		if cfg, e := newConfigStore(filepath.Join(dir, "settings.json")); e == nil && companionResponding(cfg.Get().Port) {
			openURL(settingsURL(cfg.Get().Port))
		}
		return func() {}, true, nil
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, false, nil
}
