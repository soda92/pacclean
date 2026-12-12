PKGNAME  := pacclean
PKGVER   := 0.1.2
TARBALL  := $(PKGNAME)-$(PKGVER).tar.gz
SOURCES  := main.go go.mod LICENSE README.md $(PKGNAME).8 $(PKGNAME).service $(PKGNAME).timer

.PHONY: all build test dist pkg clean

all: build

build:
	CGO_ENABLED=0 go build -buildmode=pie -trimpath \
		-ldflags "-s -w -bindnow -X main.version=$(PKGVER)" -o $(PKGNAME) .

test:
	go test ./...

dist: $(TARBALL)

$(TARBALL): $(SOURCES)
	rm -rf build/$(PKGNAME)-$(PKGVER)
	mkdir -p build/$(PKGNAME)-$(PKGVER)
	cp $(SOURCES) build/$(PKGNAME)-$(PKGVER)/
	tar --sort=name --mtime='UTC 2020-01-01' --owner=0 --group=0 --numeric-owner \
		-C build -cf - $(PKGNAME)-$(PKGVER) | gzip -n > $@

pkg: dist
	makepkg -f

clean:
	rm -rf build $(PKGNAME) $(TARBALL) src pkg *.pkg.tar.*
