#!/usr/bin/env bash
set -euo pipefail

VERSION="${VERSION:-0.1.0-dev}"
ARCH="${ARCH:-amd64}"
OUT_DIR="${OUT_DIR:-dist}"
ROOT="$(mktemp -d)"
trap 'rm -rf "$ROOT"' EXIT
chmod 0755 "$ROOT"

mkdir -p "$ROOT/DEBIAN" "$ROOT/usr/bin" "$ROOT/lib/systemd/system" \
  "$ROOT/etc/pve-routed" "$ROOT/usr/share/doc/pve-routed"

if [ -n "${PREBUILT_BIN_DIR:-}" ]; then
  install -m 0755 "$PREBUILT_BIN_DIR/pve-routed" "$ROOT/usr/bin/pve-routed"
  install -m 0755 "$PREBUILT_BIN_DIR/pve-routedctl" "$ROOT/usr/bin/pve-routedctl"
else
  CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -buildvcs=false -trimpath -ldflags="-s -w -X main.version=$VERSION" -o "$ROOT/usr/bin/pve-routed" ./cmd/pve-routed
  CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -buildvcs=false -trimpath -ldflags="-s -w -X main.version=$VERSION" -o "$ROOT/usr/bin/pve-routedctl" ./cmd/pve-routedctl
fi
install -m 0644 packaging/systemd/pve-routed.service "$ROOT/lib/systemd/system/pve-routed.service"
install -m 0644 examples/config.yaml "$ROOT/etc/pve-routed/config.yaml"
install -m 0644 README.md "$ROOT/usr/share/doc/pve-routed/README.md"
install -m 0644 LICENSE "$ROOT/usr/share/doc/pve-routed/LICENSE"
if [ -f CHANGELOG.md ]; then
  install -m 0644 CHANGELOG.md "$ROOT/usr/share/doc/pve-routed/CHANGELOG.md"
fi

sed -e "s/@VERSION@/$VERSION/g" -e "s/@ARCH@/$ARCH/g" packaging/deb/control.in > "$ROOT/DEBIAN/control"
printf '/etc/pve-routed/config.yaml\n' > "$ROOT/DEBIAN/conffiles"
mkdir -p "$OUT_DIR"
dpkg-deb --build --root-owner-group "$ROOT" "$OUT_DIR/pve-routed_${VERSION}_${ARCH}.deb"
