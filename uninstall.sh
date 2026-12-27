#!/usr/bin/env bash
set -euo pipefail
PREFIX="$HOME/.local"
rm -f "$PREFIX/bin/zzz-wallpaper-companion"
rm -f "$PREFIX/share/icons/hicolor/256x256/apps/zzz-wallpaper-companion.png"
rm -f "$PREFIX/share/applications/zzz-wallpaper-companion.desktop"
rm -f "${XDG_CONFIG_HOME:-$HOME/.config}/autostart/zzz-wallpaper-companion.desktop"
update-desktop-database "$PREFIX/share/applications" 2>/dev/null || true
if [[ "${1:-}" == "--purge" ]]; then
  rm -rf "${XDG_DATA_HOME:-$HOME/.local/share}/ZZZWallpaperCompanion"
  echo "data purged"
fi
echo "uninstalled"