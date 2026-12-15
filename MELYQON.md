# Melyqon Cloud Storage

Private, encrypted, cross-platform cloud drive built on a trimmed rclone engine
and TeraBox. Zero servers, zero paid APIs, zero manual tokens.

| Platform | Artifact | How it appears |
|---|---|---|
| Windows | `Melyqon-Cloud-Storage.exe` (installer, bundles WinFsp) | a drive letter (`T:`) |
| macOS | `Melyqon-Cloud-Storage.dmg` | a volume in Finder (NFS, no macFUSE) |
| Linux | `Melyqon-Cloud-Storage.AppImage` | a FUSE folder |
| Android | `Melyqon-Cloud-Storage.apk` | in-app + system Files app / pickers |
| iOS | `Melyqon-Cloud-Storage.ipa` | in-app browser + streaming (see docs) |

* Architecture and decisions: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
* Build, secrets, remote patching, known limits: [docs/BUILD.md](docs/BUILD.md)

Repository layout (new parts)

```
app/                    Flutter UI (all 5 platforms) + native glue plugin
cmd/melyqon-core/       desktop engine process (sidecar)
melyqon/core            engine: session, vault, HTTP API, streaming
melyqon/vault           zero-config encryption key management (tested)
melyqon/profile         signed remote endpoint profile (tested)
melyqon/browserlogin    desktop sign-in capture (tested codec)
melyqon/mounts          Windows/macOS/Linux drive mounting
melyqon/melyqonmobile   gomobile entry point for Android/iOS
remote-config/          profile.json, signed + published by CI
backend/all/all.go      trimmed: terabox + crypt + local only
backend/terabox/        patched: profile-driven, rolling cookie, auth hook
.github/workflows/      build-all.yml, publish-profile.yml
```
