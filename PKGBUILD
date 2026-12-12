# Maintainer: Jackson Wong <wjxa20152015@gmail.com>
pkgname=pacclean
pkgver=0.1.2
pkgrel=1
pkgdesc='Policy-based cleanup of the pacman package cache'
arch=('x86_64' 'aarch64')
url='https://github.com/soda92/pacclean'
license=('MIT')
depends=('pacman')
makedepends=('go' 'git')
options=('!strip' '!debug')
source=("$pkgname-$pkgver::git+$url.git#tag=v$pkgver")
sha256sums=('SKIP')

build() {
	cd "$pkgname-$pkgver"
	export CGO_ENABLED=0
	go build -buildmode=pie -trimpath \
		-ldflags "-s -w -bindnow -X main.version=$pkgver" -o "$pkgname" .
}

check() {
	cd "$pkgname-$pkgver"
	go test ./...
}

package() {
	cd "$pkgname-$pkgver"
	install -Dm755 "$pkgname" "$pkgdir/usr/bin/$pkgname"
	install -Dm644 "$pkgname.service" "$pkgdir/usr/lib/systemd/system/$pkgname.service"
	install -Dm644 "$pkgname.timer" "$pkgdir/usr/lib/systemd/system/$pkgname.timer"
	install -Dm644 "$pkgname.8" "$pkgdir/usr/share/man/man8/$pkgname.8"
	install -Dm644 LICENSE "$pkgdir/usr/share/licenses/$pkgname/LICENSE"
	install -Dm644 README.md "$pkgdir/usr/share/doc/$pkgname/README.md"
}
