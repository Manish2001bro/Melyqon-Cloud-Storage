<div align="center">

<img src="app/assets/icon/icon.png" alt="Melyqon Cloud Storage" width="120" />

# Melyqon Cloud Storage

**Your free cloud drive, made private.**
Use TeraBox like a native drive, with every file and filename encrypted on your device before it leaves.

[![Build](https://github.com/Manish2001bro/Melyqon-Cloud-Storage/actions/workflows/build-all.yml/badge.svg)](https://github.com/Manish2001bro/Melyqon-Cloud-Storage/actions/workflows/build-all.yml)
![Platforms](https://img.shields.io/badge/platforms-Windows%20%7C%20macOS%20%7C%20Linux%20%7C%20Android%20%7C%20iOS-5B3DF5)
![Status](https://img.shields.io/badge/status-early%20preview-orange)
![License](https://img.shields.io/badge/license-MIT-14B8A6)

</div>

---

> **Early preview.** The encryption engine is tested, but the app builds are still being stabilised.
> Do not store the only copy of anything important here yet. See [Status](#status) for what works today.

## Why Melyqon?

Free cloud storage is generous, but it is **not private**: the provider can read your files. Melyqon sits between you and the cloud and fixes that without servers, subscriptions or paid APIs.

- **Private by default.** File *contents* and *names* are encrypted on your device. The cloud only ever sees ciphertext.
- **Zero setup.** Sign in to TeraBox the normal way. No cookies to copy, no tokens, no vault to configure.
- **Feels native.** On desktop your cloud appears as a drive (`T:` on Windows, a volume on macOS, a folder on Linux).
- **Light on your disk.** Streams instead of syncing. Your local disk is not filled up with a copy of the cloud.
- **Free to run.** No backend, no hosting bill. Everything runs on your device; builds and updates run on GitHub.

## Download

Grab the latest build from **[Releases](https://github.com/Manish2001bro/Melyqon-Cloud-Storage/releases)**.

| Platform | File | How it appears |
|---|---|---|
| Windows | `Melyqon-Cloud-Storage.exe` | A drive letter. The installer sets up the virtual-drive driver for you. |
| macOS | `Melyqon-Cloud-Storage.dmg` | A volume in Finder (no macFUSE needed). |
| Linux | `Melyqon-Cloud-Storage.AppImage` | A folder in your file manager (FUSE). |
| Android | `Melyqon-Cloud-Storage.apk` | In the app, and in the system Files app and file pickers. |
| iOS | `Melyqon-Cloud-Storage.ipa` | In the app (browser, streaming, uploads). Unsigned, needs sideloading. |

Each release also ships a `SHA256SUMS.txt` so you can verify your download.

## How it works

```
 You ─ sign in ─▶  TeraBox's own login page   (Melyqon never sees your password)
                         │ session
                         ▼
 ┌──────────── your device ────────────┐
 │  App (Flutter)  ◀─ local API ─▶  Engine (Go)                │
 │                                   ├─ encrypts names + data  │
 │  Drive (T:)  ◀─────────────────── ├─ streams on demand      │
 │                                   └─ talks to TeraBox ──────┼──▶ ciphertext only
 └─────────────────────────────────────┘
```

1. **Sign in once.** On desktop a small browser window opens TeraBox's real login page; on mobile it is an in-app web view. Melyqon picks up the session itself and keeps it in your operating system's secure store (Keychain, Android Keystore, Windows credential store, libsecret).
2. **Create a master password.** It protects a random encryption key. You also get a **recovery key**. Keep both safe.
3. **Use it.** Open files from the drive or the app. Reads stream in memory; writes go through a small, capped cache and are cleaned up after upload.

## Security model

| | |
|---|---|
| **Encryption** | rclone `crypt`: file contents with XSalsa20-Poly1305, names and folder names encrypted. |
| **Key management** | A random 256-bit key is wrapped by your master password (Argon2id) and, separately, by a 160-bit recovery key. Changing your password does not re-encrypt your data. |
| **Where keys live** | In memory while unlocked; optionally in the OS secure store ("remember this device"). Never written to disk in clear. |
| **New device** | Sign in + master password. The wrapped key is stored in your own cloud account. |
| **Master password** | At least 10 characters. A short PIN would be brute-forceable offline, so it is deliberately not used as the vault secret. |
| **Local API** | Loopback only, random token per launch, host-header checks, an allow-list of operations, and no access to the raw unencrypted remote. |
| **Remote fixes** | Endpoint changes are delivered as a small profile signed with Ed25519. Unsigned, tampered or older profiles are rejected. |

**What stays visible to the provider:** file sizes, modification times, folder structure depth and file counts.
**If you lose both your master password and recovery key, your data cannot be recovered. By design, nobody, including us, can help.**

## Features

- Encrypted file and folder names plus contents, with no manual vault setup
- Mount as a drive on Windows, macOS and Linux
- Browse, upload, download, rename, delete and create folders in the app
- Stream video and audio with seeking, straight from the cloud, with nothing saved to disk
- Android: appears in the system Files app and any app's file picker
- Automatic session refresh in the background; one click to sign in again if TeraBox expires it
- Configurable disk cache: *Minimal* (default) or *Fast* with a hard size cap
- Patch TeraBox endpoint changes remotely, without shipping an app update

## Status

Honest snapshot of where things are:

| Area | State |
|---|---|
| Encryption engine, vault, recovery, signed remote profile | Implemented and covered by automated tests |
| Desktop engine builds (Windows, macOS, Linux) | Building in CI |
| App UI | Written; platform builds are being stabilised in CI |
| iOS | Unsigned preview build; no Files-app integration yet |
| Auto-start, tray icon, selective sync, share links | Not yet |

Known limits:

- Melyqon relies on TeraBox's **unofficial web API**. It can change or be rate-limited at any time.
- File names are limited by TeraBox to 255 bytes; encryption makes names about 1.6× longer, so keep names under roughly 140 characters.
- Desktop sign-in needs Microsoft Edge, Chrome, Chromium or Brave installed. Linux mounting needs `fusermount3`.
- Android's Files-app integration works while the app is open with the vault unlocked.
- Release signing (Android keystore, Apple Developer ID) is not configured, so builds are debug- or ad-hoc-signed. macOS users may need to right-click, then **Open**, the first time.

## Build it yourself

Everything is built by GitHub Actions. You do not need any toolchain on your machine.

1. Fork or push this repository to GitHub.
2. Generate the profile signing key once: `go run ./tools/profilesign gen`
   - Secret `MELYQON_PROFILE_SIGNING_KEY` = the private value
   - Variable `MELYQON_PROFILE_PUBLIC_KEY` = the public value
3. Enable **Settings → Pages → GitHub Actions**, run **Publish remote profile**, then set Variable `MELYQON_PROFILE_URL` to `https://<you>.github.io/<repo>/profile.json`.
4. Tag a release: `git tag v1.0.0 && git push --tags`, or run **Build all** from the Actions tab.

Details: [`docs/BUILD.md`](docs/BUILD.md). Design decisions: [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md).

### Patching a TeraBox change without an app update

Edit `remote-config/profile.json`, **raise `version`**, and push. CI signs and publishes it; installed apps apply it on next start.

```json
{ "version": 2, "paths": { "/api/check/login": "/api/check/login2" } }
```

## Repository layout

```
app/                    Flutter UI for all platforms + native glue plugin
cmd/melyqon-core/       Desktop engine process
melyqon/core            Session, vault, local API, streaming
melyqon/vault           Key management and recovery
melyqon/profile         Signed remote endpoint profile
melyqon/browserlogin    Desktop sign-in capture
melyqon/mounts          Drive mounting (Windows / macOS / Linux)
melyqon/melyqonmobile   Android / iOS entry point
backend/terabox         TeraBox driver (patched for Melyqon)
remote-config/          profile.json, signed and published by CI
.github/workflows/      build-all.yml, publish-profile.yml
```

Run the engine tests: `go test ./melyqon/...`

## Legal

Melyqon Cloud Storage is an independent project. It is **not affiliated with, endorsed by, or sponsored by TeraBox or Flextech Inc.** "TeraBox" is a trademark of its respective owner. Using an unofficial client may conflict with a provider's terms of service; you are responsible for how you use it. The software is provided **as is**, without warranty. Back up data you cannot afford to lose.

## Credits and license

Built on [rclone](https://rclone.org) and the `rclone-extra` TeraBox work by [gulp79](https://github.com/gulp79/rclone-extra), both MIT-licensed. Melyqon additions are released under the MIT License. See [`COPYING`](COPYING).

<div align="center">

**Melyqon Cloud Storage**: your files, your keys.

</div>
