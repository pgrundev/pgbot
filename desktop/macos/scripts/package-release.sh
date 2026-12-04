#!/usr/bin/env bash
# Packages build/PGBot.app (from build-app.sh) into a distributable DMG.
#
#   desktop/macos/scripts/package-release.sh            # → build/PGBot-<version>.dmg + .sha256
#
# Signing and notarization are driven by the environment; each step is skipped
# (with a note) when its inputs are absent, so the same script runs in PR CI
# (ad hoc, no notarization) and in the release job (Developer ID, notarized):
#
#   CODESIGN_IDENTITY   "Developer ID Application: … (TEAMID)" — signs the DMG
#   CODESIGN_KEYCHAIN   keychain holding that identity (CI uses a temporary one)
#   NOTARY_APPLE_ID, NOTARY_TEAM_ID, NOTARY_PASSWORD (an app-specific password)
#                       — submit to Apple's notary service and staple the ticket
#
# NOTARIZE=required makes a missing credential an error instead of a skip.
set -euo pipefail

HERE="$(cd "$(dirname "$0")/.." && pwd)"
APP="$HERE/build/PGBot.app"
[[ -d "$APP" ]] || { echo "error: $APP not found; run scripts/build-app.sh first" >&2; exit 1; }

VERSION="${VERSION:-$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$APP/Contents/Info.plist")}"
DMG="$HERE/build/PGBot-$VERSION.dmg"
IDENTITY="${CODESIGN_IDENTITY:--}"

echo "→ Checking the app bundle"
codesign --verify --deep --strict "$APP"
ARCHS="$(lipo -archs "$APP/Contents/MacOS/PGBot")"
echo "  app: $ARCHS · engine: $(lipo -archs "$APP/Contents/Resources/engine/pgbot")"
if [[ "${REQUIRE_UNIVERSAL:-}" == "1" ]] && ! { [[ "$ARCHS" == *arm64* ]] && [[ "$ARCHS" == *x86_64* ]]; }; then
  echo "error: the app binary is not universal ($ARCHS); build with full Xcode" >&2; exit 1
fi

echo "→ Building $(basename "$DMG")"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT
cp -R "$APP" "$STAGE/"
ln -s /Applications "$STAGE/Applications"
rm -f "$DMG"
hdiutil create -quiet -volname "PGBot $VERSION" -srcfolder "$STAGE" -fs HFS+ -format UDZO -ov "$DMG"

if [[ "$IDENTITY" != "-" ]]; then
  echo "→ Signing the DMG"
  SIGN=(codesign --force --timestamp --sign "$IDENTITY")
  [[ -n "${CODESIGN_KEYCHAIN:-}" ]] && SIGN+=(--keychain "$CODESIGN_KEYCHAIN")
  "${SIGN[@]}" "$DMG"
  codesign --verify "$DMG"
fi

if [[ -n "${NOTARY_APPLE_ID:-}" && -n "${NOTARY_TEAM_ID:-}" && -n "${NOTARY_PASSWORD:-}" && "$IDENTITY" != "-" ]]; then
  echo "→ Notarizing (this usually takes a few minutes)"
  xcrun notarytool submit "$DMG" --apple-id "$NOTARY_APPLE_ID" --team-id "$NOTARY_TEAM_ID" \
    --password "$NOTARY_PASSWORD" --wait --timeout 30m --output-format json > "$STAGE/notary.json"
  STATUS="$(/usr/bin/python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["status"])' "$STAGE/notary.json")"
  if [[ "$STATUS" != "Accepted" ]]; then
    ID="$(/usr/bin/python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("id",""))' "$STAGE/notary.json")"
    echo "error: notarization $STATUS" >&2
    [[ -n "$ID" ]] && xcrun notarytool log "$ID" --apple-id "$NOTARY_APPLE_ID" --team-id "$NOTARY_TEAM_ID" --password "$NOTARY_PASSWORD" >&2 || true
    exit 1
  fi
  xcrun stapler staple "$DMG"
  xcrun stapler validate "$DMG"
  spctl --assess --type open --context context:primary-signature -v "$DMG"
elif [[ "${NOTARIZE:-}" == "required" ]]; then
  echo "error: notarization required but CODESIGN_IDENTITY or NOTARY_* is missing" >&2; exit 1
else
  echo "  (not notarized: Gatekeeper will block this DMG on other Macs)"
fi

(cd "$(dirname "$DMG")" && shasum -a 256 "$(basename "$DMG")" > "$(basename "$DMG").sha256")
echo "✓ $DMG"
cat "$DMG.sha256"
