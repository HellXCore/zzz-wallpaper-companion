pkgname=zzz-wallpaper-companion-linux
pkgver=1.4.2
pkgrel=1
pkgdesc="Linux port of the ZZZ TV wallpaper companion"
arch=(x86_64 aarch64)
url="https://github.com/HellXCore/zzz-wallpaper-companion"
license=(MIT)
depends=(gtk3 libayatana-appindicator-gtk3 ffmpeg)
makedepends=(go git pkg-config)
source=("git+$url.git")
sha256sums=(SKIP)

pkgver() {
  cd zzz-wallpaper-companion
  sed -n 's/^[[:space:]]*version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' internal/companion/app.go | head -n1
}
build() {
  cd zzz-wallpaper-companion
  go build -trimpath -ldflags "-s -w" -o dist/zzz-wallpaper-companion ./cmd/companion
}
package() {
  cd zzz-wallpaper-companion
  install -Dm755 dist/zzz-wallpaper-companion "$pkgdir/usr/bin/zzz-wallpaper-companion"
  install -Dm644 linuxres/icon.png "$pkgdir/usr/share/icons/hicolor/256x256/apps/zzz-wallpaper-companion.png"
  sed "s|@BIN@|/usr/bin/zzz-wallpaper-companion|" linuxres/zzz-wallpaper-companion.desktop \
    | install -Dm644 /dev/stdin "$pkgdir/usr/share/applications/zzz-wallpaper-companion.desktop"
}