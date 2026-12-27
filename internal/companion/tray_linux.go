//go:build linux

package companion

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"time"

	"fyne.io/systray"
	"github.com/Garruvex/zzz-wallpaper-companion/linuxres"
)

func fatalDialog(title, message string) { log.Printf("%s: %s", title, message) }
func infoDialog(title, message string)  { log.Printf("%s: %s", title, message) }

func runTray(config *ConfigStore, dataDir string, resolver *Resolver, updater *UpdateManager, requestQuit func(), settingsPort int, connectionWarning string) error {
	onReady := func() {
		systray.SetIcon(linuxres.IconPNG)
		systray.SetTitle("ZZZ Companion")
		tooltip := "ZZZ Wallpaper Companion"
		if connectionWarning != "" {
			tooltip = connectionWarning
		}
		systray.SetTooltip(tooltip)

		settings := systray.AddMenuItem("Settings", "Open companion settings")
		updateYTDLP := systray.AddMenuItem("Update yt-dlp", "Update the YouTube resolver")
		fixWallpaper := systray.AddMenuItem("Fix wallpaper media banner", "Apply the Linux media-integration shim")
		games := systray.AddMenuItem("Games", "Manage game cartridges")
		dates := systray.AddMenuItem("Important Dates", "Birthdays and events")
		holidays := systray.AddMenuItem("Public Holidays", "Country and region")
		systray.AddSeparator()
		folder := systray.AddMenuItem("Open data folder", "")
		systray.AddSeparator()
		quit := systray.AddMenuItem("Quit", "Stop the companion")

		go func() {
			for {
				select {
				case <-settings.ClickedCh:
					openURL(pageURL(settingsPort, "/settings"))
				case <-games.ClickedCh:
					openURL(pageURL(settingsPort, "/games"))
				case <-dates.ClickedCh:
					openURL(pageURL(settingsPort, "/dates"))
				case <-holidays.ClickedCh:
					openURL(pageURL(settingsPort, "/holidays"))
				case <-folder.ClickedCh:
					openURL(dataDir)
				case <-updateYTDLP.ClickedCh:
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
						defer cancel()
						if err := resolver.Update(ctx); err != nil {
							log.Printf("yt-dlp update: %v", err)
						} else {
							log.Print("yt-dlp updated")
						}
					}()
				case <-fixWallpaper.ClickedCh:
					go func() {
						if _, err := applyWallpaperPatch(dataDir); err != nil {
							log.Printf("wallpaper fix: %v", err)
						} else {
							log.Print("wallpaper fix applied")
						}
					}()
				case <-quit.ClickedCh:
					requestQuit()
					systray.Quit()
					return
				}
			}
		}()
	}
	systray.Run(onReady, func() {})
	return nil
}

func pageURL(port int, path string) string {
	return fmt.Sprintf("http://127.0.0.1:%d%s", port, path)
}

func openURL(target string) { _ = exec.Command("xdg-open", target).Start() }
