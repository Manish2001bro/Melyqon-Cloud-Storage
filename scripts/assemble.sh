#!/usr/bin/env bash
# Combine the Melyqon overlay with the rclone-extra source zip.
#   ./assemble.sh rclone-extra-master.zip melyqon-overlay.zip [outdir]
set -euo pipefail
SRC="${1:?rclone-extra zip}"; OVL="${2:?overlay zip}"; OUT="${3:-melyqon-cloud-storage}"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
unzip -q "$SRC" -d "$tmp/src"
root="$(find "$tmp/src" -mindepth 1 -maxdepth 1 -type d | head -1)"
rm -rf "$OUT"; mv "$root" "$OUT"
unzip -q -o "$OVL" -d "$OUT"
# the upstream workflows would also fire on tags and fight with ours
rm -f "$OUT/.github/workflows/build.yml" "$OUT/.github/workflows/update-flake.yml"
cat >> "$OUT/.gitignore" <<'GI'
app/build/
app/.dart_tool/
app/android/
app/ios/
app/macos/
app/windows/
app/linux/
app/pubspec.lock
app/packages/melyqon_core/android/libs/*.aar
app/packages/melyqon_core/ios/Frameworks/
dist/
GI
( cd "$OUT" && git init -q && git add -A && git -c user.name="${GIT_AUTHOR_NAME:-Melyqon}" -c user.email="${GIT_AUTHOR_EMAIL:-dev@melyqon.com}" commit -qm "Melyqon Cloud Storage: initial import" ) || true
echo "Ready: $OUT  (git remote add origin <url> && git push -u origin main)"
