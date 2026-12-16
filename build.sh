#!/bin/bash
# Builds and signs HFSync.app.
#   ./build.sh [app DIR]    signed app, for this Mac, in DIR (dist if not given)
#   ./build.sh release DIR  signed and notarized app, and HFSync-arm64.zip with it, in DIR
#   ./build.sh server DIR   browser-testable build (Wails server mode) in DIR
# A release needs NOTARY_PROFILE (a notarytool keychain profile), or an App Store
# Connect API key: NOTARY_KEY (the .p8 file), NOTARY_KEY_ID and NOTARY_ISSUER_ID.
# VERSION, if set, is the app's version.
# Work happens in a temporary copy: exFAT disks are slow with many small files
# and add "._" files, which would end up in the app and break its signature.
set -euo pipefail
export COPYFILE_DISABLE=1
SRC=$(cd "$(dirname "$0")" && pwd)
WORK="$HOME/Library/Caches/HFSync-build"
WAILS=github.com/wailsapp/wails/v3@v3.1.0
IDENTITY=${IDENTITY:-"Developer ID Application"}

MODE=${1:-app}
case "$MODE" in
  app) DIR=${2:-"$SRC/dist"} ;;
  release|server) DIR=${2:?target folder} ;;
  *) echo "usage: $0 [app DIR | release DIR | server DIR]" >&2; exit 2 ;;
esac
mkdir -p "$DIR"
DIR=$(cd "$DIR" && pwd)
if [ "$MODE" = release ]; then
  if [ -n "${NOTARY_KEY:-}" ]; then
    NOTARY=(--key "$NOTARY_KEY" --key-id "${NOTARY_KEY_ID:?}" --issuer "${NOTARY_ISSUER_ID:?}")
  else
    NOTARY=(--keychain-profile "${NOTARY_PROFILE:?set NOTARY_PROFILE, or NOTARY_KEY, NOTARY_KEY_ID and NOTARY_ISSUER_ID}")
  fi
fi

mkdir -p "$WORK/src"
rsync -a --delete --exclude .git --exclude /dist --exclude node_modules --exclude 'frontend/dist' --exclude 'frontend/bindings' --exclude '._*' --exclude .DS_Store "$SRC/" "$WORK/src/"
cd "$WORK/src"
mkdir -p frontend/dist && touch frontend/dist/index.html
(cd /tmp && GOBIN="$WORK/bin" go install "${WAILS%@*}/cmd/wails3@${WAILS#*@}")
"$WORK/bin/wails3" generate bindings -ts -clean -d frontend/bindings
(cd frontend && npm install --no-audit --no-fund --loglevel=error && npm run build)

# The oldest macOS it runs on. Go's linker sets one of its own unless told twice.
MIN=$(plutil -extract LSMinimumSystemVersion raw build/darwin/Info.plist)
export MACOSX_DEPLOYMENT_TARGET=$MIN CGO_ENABLED=1 CGO_CFLAGS=-mmacosx-version-min=$MIN CGO_LDFLAGS=-mmacosx-version-min=$MIN
LDFLAGS="-extldflags=-mmacosx-version-min=$MIN"
if [ "$MODE" = server ]; then
  go build -tags production,server -ldflags "$LDFLAGS" -o "$DIR/hfsync-server" .
  exit
fi

APP="$WORK/HFSync.app"
rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
go build -tags production -trimpath -buildvcs=false -ldflags "-s -w $LDFLAGS" -o "$APP/Contents/MacOS/HFSync" .
cp build/darwin/Info.plist "$APP/Contents/"
if [ -n "${VERSION:-}" ]; then
  plutil -replace CFBundleShortVersionString -string "$VERSION" "$APP/Contents/Info.plist"
  plutil -replace CFBundleVersion -string "$VERSION" "$APP/Contents/Info.plist"
fi
cp LICENSE build/darwin/icon.icns "$APP/Contents/Resources/"
xattr -cr "$APP"
codesign --force --options runtime --timestamp --sign "$IDENTITY" "$APP"
codesign --verify --strict "$APP"

if [ "$MODE" = release ]; then
  ditto -c -k --keepParent "$APP" "$WORK/notarize.zip"
  echo "Notarizing (this takes a few minutes)..."
  xcrun notarytool submit "$WORK/notarize.zip" "${NOTARY[@]}" --wait --timeout 2h --output-format json > "$WORK/notarize.json" || true
  if [ "$(plutil -extract status raw "$WORK/notarize.json" 2>/dev/null)" != Accepted ]; then
    cat "$WORK/notarize.json" >&2
    ID=$(plutil -extract id raw "$WORK/notarize.json" 2>/dev/null) && xcrun notarytool log "$ID" "${NOTARY[@]}" >&2
    echo "ERROR: notarization failed" >&2
    exit 1
  fi
  xcrun stapler staple -q "$APP"
  xcrun stapler validate -q "$APP"
  spctl --assess --type execute "$APP"
  rm -f "$DIR/HFSync-arm64.zip"
  ditto -c -k --keepParent "$APP" "$DIR/HFSync-arm64.zip"
fi

OUT="$DIR/HFSync.app"
rm -rf "$OUT"
ditto --norsrc --noextattr --noacl "$APP" "$OUT"
find "$OUT" -name '._*' -delete
codesign --verify --strict --verbose=1 "$OUT"
echo "Built $OUT"
