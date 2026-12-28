#!/usr/bin/env bash
# Check the Makefile's nFPM path independently of GoReleaser snapshots.
set -euo pipefail

version=v9.9.9
revision=$(git rev-parse --short HEAD)
work=$(mktemp -d)
pid=
cleanup() {
  if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; fi
  rm -rf "$work"
}
trap cleanup EXIT

# Build the current working files in an empty tree so old packages can't pass.
cp -R Makefile go.mod go.sum main.go exporter package pg_exporter.yml LICENSE "$work/"
cd "$work"
make -j2 VERSION="$version" GIT_REVISION="$revision" release-linux

dist=dist/$version
host="$(go env GOHOSTOS)/$(go env GOHOSTARCH)"
for arch in amd64 arm64; do
  case "$arch" in
    amd64) rpm_arch=x86_64 ;;
    arm64) rpm_arch=aarch64 ;;
  esac
  name=pg_exporter-$version.linux-$arch
  rpm="$dist/pg-exporter-${version#v}-1.$rpm_arch.rpm"
  deb="$dist/pg-exporter_${version#v}-1_$arch.deb"
  echo "Checking $name, $rpm and $deb"
  rpm_meta=$(rpm --dbpath "$work/rpmdb" -qp --qf '%{VERSION}-%{RELEASE} %{ARCH}' "$rpm")
  test "$rpm_meta" = "${version#v}-1 $rpm_arch"
  test "$(dpkg-deb -f "$deb" Version)" = "${version#v}-1"
  test "$(dpkg-deb -f "$deb" Architecture)" = "$arch"

  tar -xzf "$dist/$name.tar.gz"
  binary="$name/pg_exporter"
  bsdtar -xOf "$rpm" ./usr/bin/pg_exporter | cmp - "$binary"
  dpkg-deb --fsys-tarfile "$deb" | tar -xOf - ./usr/bin/pg_exporter | cmp - "$binary"
  go version -m "$binary" > build.txt
  grep -q "GOARCH=$arch$" build.txt

  # CI registers QEMU for the other Linux architecture. On cross-build hosts
  # without emulation, check the linker inputs recorded in the binary.
  if [[ "$host" != "linux/$arch" && ! -e "/proc/sys/fs/binfmt_misc/qemu-$rpm_arch" ]]; then
    grep -Fq "exporter.Version=$version'" build.txt
    grep -Fq "exporter.Revision=$revision'" build.txt
    continue
  fi

  # A missing socket keeps the test off real databases.
  "$binary" --version 2>&1 | grep -F "pg_exporter $version "
  addr="127.0.0.1:$((20000 + RANDOM))"
  "$binary" --web.listen-address="$addr" --config="$name/pg_exporter.yml" \
    --url="postgresql:///postgres?host=$work" --no-auto-discovery > exporter.log 2>&1 &
  pid=$!
  curl -fs --max-time 5 --retry-connrefused --retry 5 --retry-delay 1 "http://$addr/metrics" > metrics || {
    cat exporter.log >&2
    exit 1
  }
  grep '^pg_exporter_build_info{' metrics | grep -F "version=\"$version\"" | grep -F "revision=\"$revision\""
  kill "$pid"
  wait "$pid" || true
  pid=
done
