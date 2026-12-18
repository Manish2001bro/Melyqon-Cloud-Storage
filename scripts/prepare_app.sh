#!/usr/bin/env bash
# Generates the Flutter platform scaffolding for the requested platform and
# applies Melyqon branding + native settings. Idempotent. Run from repo root.
#   scripts/prepare_app.sh android|ios|windows|macos|linux
set -euo pipefail
PLATFORM="${1:?platform}"
cd "$(dirname "$0")/../app"
APP_NAME="Melyqon Cloud Storage"

flutter create --platforms="$PLATFORM" --org com.melyqon --project-name cloudstorage \
  --description "Melyqon Cloud Storage" . >/dev/null
flutter pub get
if [ -f "tool/icons_$PLATFORM.yaml" ]; then
  dart run flutter_launcher_icons -f "tool/icons_$PLATFORM.yaml"
fi

case "$PLATFORM" in
android)
  # Newer Android build tools reject the old "proguard-android.txt" that some
  # published plugins still reference. Point them at the optimizing variant.
  grep -rl "proguard-android.txt" "$HOME"/.pub-cache/hosted/pub.dev/*/android 2>/dev/null \
    | xargs -r sed -i "s/proguard-android\.txt/proguard-android-optimize.txt/g"
  # Some published plugins still compile against an old SDK (e.g. file_picker
  # = 34) while Flutter's own libraries now require 36. Force every Android
  # subproject to compileSdk 36 (reflection keeps it independent of AGP DSL).
  for rootf in android/build.gradle.kts android/build.gradle; do
    [ -f "$rootf" ] || continue
    if [[ "$rootf" == *.kts ]]; then
      cat >> "$rootf" <<'KTS'

subprojects {
    val forceSdk = Action<Project> {
        val ext = extensions.findByName("android")
        if (ext != null) {
            ext.javaClass.methods.firstOrNull { it.name == "setCompileSdk" && it.parameterCount == 1 }
                ?.invoke(ext, 36)
        }
    }
    if (state.executed) forceSdk.execute(this) else afterEvaluate(forceSdk)
}
KTS
    else
      cat >> "$rootf" <<'GRV'

subprojects { sp ->
    def forceSdk = {
        def ext = sp.extensions.findByName("android")
        if (ext != null) { ext.compileSdk = 36 }
    }
    if (sp.state.executed) { forceSdk() } else { sp.afterEvaluate { forceSdk() } }
}
GRV
    fi
  done
  M=android/app/src/main/AndroidManifest.xml
  sed -i "s/android:label=\"cloudstorage\"/android:label=\"$APP_NAME\"/" "$M"
  # Android Auto Backup restores the encrypted login store without its Keystore
  # key, which silently logs the user out after a reinstall/restore.
  grep -q 'android:allowBackup' "$M" || sed -i 's/<application/<application android:allowBackup="false"/' "$M"
  for f in android/app/build.gradle.kts android/app/build.gradle; do
    [ -f "$f" ] || continue
    sed -i -E 's/minSdk(Version)?[ =]+flutter\.minSdkVersion/minSdk = 26/' "$f"
    mkdir -p android/app/libs
    cp packages/melyqon_core/android/libs/melyqon.aar android/app/libs/melyqon.aar
    if [[ "$f" == *.kts ]]; then
      printf '\ndependencies {\n    implementation(files("libs/melyqon.aar"))\n}\n' >> "$f"
    else
      printf '\ndependencies {\n    implementation files("libs/melyqon.aar")\n}\n' >> "$f"
    fi
  done
  ;;
ios)
  PL=ios/Runner/Info.plist
  /usr/libexec/PlistBuddy -c "Set :CFBundleDisplayName $APP_NAME" "$PL" || \
    /usr/libexec/PlistBuddy -c "Add :CFBundleDisplayName string $APP_NAME" "$PL"
  /usr/libexec/PlistBuddy -c "Set :CFBundleName $APP_NAME" "$PL" || true
  /usr/libexec/PlistBuddy -c "Add :NSAppTransportSecurity dict" "$PL" 2>/dev/null || true
  /usr/libexec/PlistBuddy -c "Add :NSAppTransportSecurity:NSAllowsLocalNetworking bool true" "$PL" 2>/dev/null || true
  # Downloads land in the app's Documents folder; these keys show it in the
  # Files app under On My iPhone > Melyqon Cloud Storage.
  /usr/libexec/PlistBuddy -c "Add :UIFileSharingEnabled bool true" "$PL" 2>/dev/null || true
  /usr/libexec/PlistBuddy -c "Add :LSSupportsOpeningDocumentsInPlace bool true" "$PL" 2>/dev/null || true
  ;;
macos)
  sed -i '' -E "s/^PRODUCT_NAME = .*/PRODUCT_NAME = $APP_NAME/" macos/Runner/Configs/AppInfo.xcconfig
  sed -i '' -E "s/^PRODUCT_COPYRIGHT = .*/PRODUCT_COPYRIGHT = Copyright © 2026 Melyqon. All rights reserved./" macos/Runner/Configs/AppInfo.xcconfig
  PL=macos/Runner/Info.plist
  /usr/libexec/PlistBuddy -c "Add :NSAppTransportSecurity dict" "$PL" 2>/dev/null || true
  /usr/libexec/PlistBuddy -c "Add :NSAppTransportSecurity:NSAllowsLocalNetworking bool true" "$PL" 2>/dev/null || true
  # Not sandboxed: the app launches its engine and mounts a volume (NFS).
  for e in DebugProfile Release; do
    cat > "macos/Runner/$e.entitlements" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>com.apple.security.app-sandbox</key><false/>
  <key>com.apple.security.network.client</key><true/>
  <key>com.apple.security.network.server</key><true/>
</dict></plist>
PLIST
  done
  ;;
windows)
  # flutter_inappwebview_windows uses <experimental/coroutine>, which the newest
  # MSVC STL turns into a hard error unless this macro is defined. Defining it
  # in CMake (before the plugins are added) covers every target.
  sed -i 's/^project(\(.*\))$/project(\1)\nadd_compile_definitions(_SILENCE_EXPERIMENTAL_COROUTINE_DEPRECATION_WARNINGS)/' windows/CMakeLists.txt
  grep -n "SILENCE_EXPERIMENTAL" windows/CMakeLists.txt
  sed -i 's/L"cloudstorage"/L"Melyqon Cloud Storage"/' windows/runner/main.cpp
  sed -i -E 's/(VALUE "(FileDescription|ProductName)", ")[^"]*"/\1Melyqon Cloud Storage"/; s/(VALUE "CompanyName", ")[^"]*"/\1Melyqon"/' windows/runner/Runner.rc
  ;;
linux)
  sed -i 's/"cloudstorage"/"Melyqon Cloud Storage"/g' linux/runner/my_application.cc
  ;;
esac
echo "prepared $PLATFORM"
