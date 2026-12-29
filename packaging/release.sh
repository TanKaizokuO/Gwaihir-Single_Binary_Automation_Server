#!/usr/bin/env bash
# Builds the release archives into dist/.
#
#   packaging/release.sh            version from git describe
#   VERSION=v0.1.0 packaging/release.sh
#
# Needs Go, GNU tar, zip and sha256sum. Publishes nothing.
set -euo pipefail

cd "$(dirname "$0")/.."

if [ ! -d cmd/gwaihir ]; then
	echo "release: cmd/gwaihir does not exist, nothing to build" >&2
	exit 1
fi

VERSION=${VERSION:-$(git describe --tags --always --dirty)}
if ! [[ $VERSION =~ ^[A-Za-z0-9][A-Za-z0-9._+-]*$ ]]; then
	echo "release: VERSION '$VERSION' has characters that do not belong in a file name" >&2
	exit 1
fi
COMMIT=$(git rev-parse HEAD)
# The commit's time, so that the same commit gives the same archives.
EPOCH=${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct)}
DATE=$(date -u -d "@$EPOCH" +%Y-%m-%dT%H:%M:%SZ)

go run ./packaging/notices -check

out=dist
work=$out/work
rm -rf "$out"
mkdir -p "$work"

archives=()
for target in linux/amd64 linux/arm64 linux/armv7 darwin/amd64 darwin/arm64 windows/amd64; do
	os=${target%/*}
	arch=${target#*/}
	goarch=$arch
	goarm=
	if [ "$arch" = armv7 ]; then
		goarch=arm
		goarm=7
	fi
	name=gwaihir_${VERSION}_${os}_${arch}
	dir=$work/$name
	mkdir -p "$dir"
	bin=gwaihir
	[ "$os" = windows ] && bin=gwaihir.exe

	echo "building $name"
	# timetzdata: the binary carries the time zones, for systems without them.
	CGO_ENABLED=0 GOOS=$os GOARCH=$goarch GOARM=$goarm go build -trimpath -tags timetzdata \
		-ldflags "-s -w -X main.version=$VERSION -X main.commit=$COMMIT -X main.date=$DATE" \
		-o "$dir/$bin" ./cmd/gwaihir

	cp LICENSE THIRD_PARTY_NOTICES.md README.md "$dir/"
	cp -R docs "$dir/docs"
	if [ "$os" = linux ]; then
		cp -R packaging/systemd "$dir/systemd"
	fi

	if [ "$os" = windows ]; then
		find "$dir" -exec touch -d "@$EPOCH" {} +
		(cd "$work" && find "$name" -type f | LC_ALL=C sort | TZ=UTC zip -q -X "../$name.zip" -@)
		archives+=("$name.zip")
	else
		tar -C "$work" --sort=name --mtime="@$EPOCH" --owner=0 --group=0 --numeric-owner \
			-cf - "$name" | gzip -n >"$out/$name.tar.gz"
		archives+=("$name.tar.gz")
	fi
done
rm -rf "$work"

(cd "$out" && sha256sum "${archives[@]}" >SHA256SUMS)

# ============================================================================
# SIGNING STEP: needs the OWNER'S KEY. This script never creates one.
#
# Set RELEASE_SIGNING_KEY to the path of the owner's SSH signing key to write
# dist/SHA256SUMS.sig. Without it the checksums are NOT signed.
# ============================================================================
if [ -n "${RELEASE_SIGNING_KEY:-}" ]; then
	ssh-keygen -Y sign -f "$RELEASE_SIGNING_KEY" -n gwaihir-release "$out/SHA256SUMS"
	echo "signed: $out/SHA256SUMS.sig"
else
	echo "NOT SIGNED: set RELEASE_SIGNING_KEY to sign $out/SHA256SUMS"
fi

ls -l "$out"
