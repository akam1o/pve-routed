#!/usr/bin/env bash
set -euo pipefail

VERSION="${VERSION:-0.1.0-dev}"
ARCH="${ARCH:-amd64}"
OUT_DIR="${OUT_DIR:-dist}"
ROOT="$(mktemp -d)"
trap 'rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/DEBIAN" "$ROOT/usr/bin" "$ROOT/lib/systemd/system" \
  "$ROOT/etc/pve-routed" "$ROOT/usr/share/doc/pve-routed"

GOOS=linux GOARCH="$ARCH" go build -o "$ROOT/usr/bin/pve-routed" ./cmd/pve-routed
GOOS=linux GOARCH="$ARCH" go build -o "$ROOT/usr/bin/pve-routedctl" ./cmd/pve-routedctl
install -m 0644 packaging/systemd/pve-routed.service "$ROOT/lib/systemd/system/pve-routed.service"
install -m 0644 examples/config.yaml "$ROOT/etc/pve-routed/config.yaml"
install -m 0644 README.md "$ROOT/usr/share/doc/pve-routed/README.md"

sed -e "s/@VERSION@/$VERSION/g" -e "s/@ARCH@/$ARCH/g" packaging/deb/control.in > "$ROOT/DEBIAN/control"
printf '/etc/pve-routed/config.yaml\n' > "$ROOT/DEBIAN/conffiles"
mkdir -p "$OUT_DIR"
dpkg-deb --build --root-owner-group "$ROOT" "$OUT_DIR/pve-routed_${VERSION}_${ARCH}.deb"
