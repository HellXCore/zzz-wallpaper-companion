#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
VERSION=$(sed -n 's/^[[:space:]]*version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' internal/companion/app.go | head -n1)
BUILD=$(date -u +%Y%m%d.%H%M%S)
PKG=github.com/HellXCore/zzz-wallpaper-companion/internal/companion
LDFLAGS="-s -w -X $PKG.version=$VERSION -X $PKG.buildNumber=$BUILD"
for a in "$@"; do [[ $a == --test ]] && go test ./...; done
go build -trimpath -ldflags "$LDFLAGS" -o dist/zzz-wallpaper-companion ./cmd/companion

PREFIX="$HOME/.local"; BIN="$PREFIX/bin/zzz-wallpaper-companion"
install -Dm755 dist/zzz-wallpaper-companion "$BIN"
install -Dm644 linuxres/icon.png "$PREFIX/share/icons/hicolor/256x256/apps/zzz-wallpaper-extension.png"
tmp=$(mktemp); sed "s|@BIN@|$BIN|" linuxres/zzz-wallpaper-extension.desktop > "$tmp"
install -Dm644 "$tmp" "$PREFIX/share/applications/zzz-wallpaper-extension.desktop"
for a in "$@"; do [[ $a == --autostart ]] && install -Dm644 "$tmp" "${XDG_CONFIG_HOME:-$HOME/.config}/autostart/zzz-wallpaper-extension.desktop"; done
rm -f "$tmp"
update-desktop-database "$PREFIX/share/applications" 2>/dev/null || true
command -v kbuildsycoca6 >/dev/null && kbuildsycoca6 --noincremental >/dev/null 2>&1 || true
systemctl --user daemon-reload 2>/dev/null || true
echo "installed $VERSION (build $BUILD)"