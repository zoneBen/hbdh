#!/usr/bin/env bash
# Build every release artifact described in docs/打包规范.txt.
#
# Usage:
#   bash scripts/package.sh                 # version from git describe
#   VERSION=1.2.3 bash scripts/package.sh
#
# Outputs to dist/:
#   hbdh_<v>_amd64.deb / _arm64.deb / _armhf.deb
#   hbdh-<v>-1.x86_64.rpm / -1.aarch64.rpm
#   hbdh_<v>_linux_amd64.tar.gz / _linux_arm64.tar.gz / _linux_armv7.tar.gz
#   hbdh_<v>_windows_amd64.zip
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

ARTIFACT_VERSION="${VERSION:-}"
if [ -z "$ARTIFACT_VERSION" ]; then
    ARTIFACT_VERSION="$(git describe --tags --always --dirty 2>/dev/null || true)"
fi
ARTIFACT_VERSION="${ARTIFACT_VERSION:-0.0.0-dev}"
ARTIFACT_VERSION="${ARTIFACT_VERSION#v}"
# RPM forbids hyphens in the version field; keep the artifact name readable.
PKG_VERSION="${ARTIFACT_VERSION//-/.}"

COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}"
BUILD_DATE="${BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"

DIST="$ROOT/dist"
BUILD="$ROOT/build"
BIN="$BUILD/bin"
STAGE="$BUILD/stage"

export ROOT

echo "==> HBDH ${ARTIFACT_VERSION} (${COMMIT})"

rm -rf "$DIST" "$BUILD"
mkdir -p "$DIST" "$BIN" "$STAGE"

LDFLAGS=(
    -s -w
    -X "github.com/zoneBen/hbdh/internal/buildinfo.Version=${ARTIFACT_VERSION}"
    -X "github.com/zoneBen/hbdh/internal/buildinfo.Commit=${COMMIT}"
    -X "github.com/zoneBen/hbdh/internal/buildinfo.BuildDate=${BUILD_DATE}"
)

build() {
    local goos="$1" goarch="$2" goarm="$3" package="$4" output="$5"
    echo "==> build ${package} ${goos}/${goarch}${goarm:+/armv${goarm}}"
    if [ -n "$goarm" ]; then
        GOOS="$goos" GOARCH="$goarch" GOARM="$goarm" CGO_ENABLED=0 \
            go build -trimpath -buildvcs=false -ldflags "${LDFLAGS[*]}" \
            -o "$BIN/$output" "./cmd/$package"
    else
        GOOS="$goos" GOARCH="$goarch" CGO_ENABLED=0 \
            go build -trimpath -buildvcs=false -ldflags "${LDFLAGS[*]}" \
            -o "$BIN/$output" "./cmd/$package"
    fi
}

build linux amd64 "" hbdh hbdh-linux-amd64
build linux amd64 "" hbdh-sim hbdh-sim-linux-amd64
build linux arm64 "" hbdh hbdh-linux-arm64
build linux arm64 "" hbdh-sim hbdh-sim-linux-arm64
build linux arm 7 hbdh hbdh-linux-armv7
build linux arm 7 hbdh-sim hbdh-sim-linux-armv7
build windows amd64 "" hbdh hbdh-windows-amd64.exe
build windows amd64 "" hbdh-sim hbdh-sim-windows-amd64.exe

stage_linux() {
    local arch="$1" binary="$2" simulator="$3"
    local dir="$STAGE/hbdh-${ARTIFACT_VERSION}-linux-${arch}"
    mkdir -p "$dir"
    cp "$BIN/$binary" "$dir/hbdh"
    cp "$BIN/$simulator" "$dir/hbdh-sim"
    cp packaging/install.sh packaging/uninstall.sh packaging/hbdh.service README.md "$dir/"
    chmod 0755 "$dir/hbdh" "$dir/hbdh-sim" "$dir/install.sh" "$dir/uninstall.sh"
    chmod 0644 "$dir/hbdh.service" "$dir/README.md"
    tar -czf "$DIST/hbdh_${ARTIFACT_VERSION}_linux_${arch}.tar.gz" -C "$dir" .
    echo "==> dist/hbdh_${ARTIFACT_VERSION}_linux_${arch}.tar.gz"
}

stage_linux amd64 hbdh-linux-amd64 hbdh-sim-linux-amd64
stage_linux arm64 hbdh-linux-arm64 hbdh-sim-linux-arm64
stage_linux armv7 hbdh-linux-armv7 hbdh-sim-linux-armv7

WINSTAGE="$STAGE/hbdh-${ARTIFACT_VERSION}-windows-amd64"
mkdir -p "$WINSTAGE"
cp "$BIN/hbdh-windows-amd64.exe" "$WINSTAGE/hbdh.exe"
cp "$BIN/hbdh-sim-windows-amd64.exe" "$WINSTAGE/hbdh-sim.exe"
cp README.md "$WINSTAGE/"
# cmd.exe is happiest with CRLF batch files regardless of the build host.
sed -e 's/\r$//' -e 's/$/\r/' packaging/install.bat > "$WINSTAGE/install.bat"
sed -e 's/\r$//' -e 's/$/\r/' packaging/uninstall.bat > "$WINSTAGE/uninstall.bat"
go run ./tools/zipdir "$DIST/hbdh_${ARTIFACT_VERSION}_windows_amd64.zip" \
    "$WINSTAGE/hbdh.exe" "$WINSTAGE/hbdh-sim.exe" "$WINSTAGE/install.bat" \
    "$WINSTAGE/uninstall.bat" "$WINSTAGE/README.md"
echo "==> dist/hbdh_${ARTIFACT_VERSION}_windows_amd64.zip"

nfpm_cmd() {
    if command -v nfpm >/dev/null 2>&1; then
        nfpm "$@"
    else
        go run github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.43.0 "$@"
    fi
}

# Paths inside an nfpm config are not converted by MSYS/Git Bash when nfpm is a
# native Windows binary, so use Windows drive paths when available.
native_path() {
    if command -v cygpath >/dev/null 2>&1; then
        cygpath -m "$1"
    else
        printf '%s' "$1"
    fi
}

escape_sed() {
    printf '%s' "$1" | sed -e 's/[&|\\]/\\&/g'
}

render_nfpm_config() {
    local arch="$1" binary="$2" simulator="$3" output="$4"
    local native_binary native_simulator native_root
    native_binary="$(native_path "$BIN/$binary")"
    native_simulator="$(native_path "$BIN/$simulator")"
    native_root="$(native_path "$ROOT")"
    sed \
        -e "s|__ARCH__|$(escape_sed "$arch")|g" \
        -e "s|__VERSION__|$(escape_sed "$PKG_VERSION")|g" \
        -e "s|__BINARY__|$(escape_sed "$native_binary")|g" \
        -e "s|__SIM_BINARY__|$(escape_sed "$native_simulator")|g" \
        -e "s|__ROOT__|$(escape_sed "$native_root")|g" \
        packaging/nfpm.yaml > "$output"
}

package_one() {
    local packager="$1" arch="$2" binary="$3" simulator="$4" target="$5"
    local config="$BUILD/nfpm-${packager}-${arch}.yaml"
    echo "==> ${packager} ${arch}"
    render_nfpm_config "$arch" "$binary" "$simulator" "$config"
    nfpm_cmd package --config "$config" --packager "$packager" --target "$target"
}

package_one deb amd64 hbdh-linux-amd64 hbdh-sim-linux-amd64 "$DIST/hbdh_${ARTIFACT_VERSION}_amd64.deb"
package_one deb arm64 hbdh-linux-arm64 hbdh-sim-linux-arm64 "$DIST/hbdh_${ARTIFACT_VERSION}_arm64.deb"
package_one deb armhf hbdh-linux-armv7 hbdh-sim-linux-armv7 "$DIST/hbdh_${ARTIFACT_VERSION}_armhf.deb"
package_one rpm x86_64 hbdh-linux-amd64 hbdh-sim-linux-amd64 "$DIST/hbdh-${ARTIFACT_VERSION}-1.x86_64.rpm"
package_one rpm aarch64 hbdh-linux-arm64 hbdh-sim-linux-arm64 "$DIST/hbdh-${ARTIFACT_VERSION}-1.aarch64.rpm"

echo
echo "==> artifacts:"
ls -lh "$DIST"
