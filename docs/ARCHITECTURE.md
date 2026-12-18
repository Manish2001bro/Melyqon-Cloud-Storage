# Architecture and decisions

## Stack

| Layer | Choice | Why |
|---|---|---|
| Engine | Go: rclone-extra trimmed to `terabox` + `crypt` + `local` + VFS | Reuses the working TeraBox driver, chunked upload, crypt and the VFS/mount stack instead of rewriting them. One language for desktop and mobile (gomobile). |
| UI | Flutter (Dart), one codebase | The only mainstream toolkit that builds APK, IPA, exe, dmg and AppImage from one tree, with first-class native cookie access in mobile web views. |
| Desktop link | Engine runs as a sidecar process, loopback HTTP + per-launch random token | Crash isolation, no CGO in the UI process, drive mounts die with the engine. |
| Mobile link | Engine compiled with gomobile and run in-process; same loopback API | The UI has exactly one client implementation. |
| Mounts | Windows `cmount` (WinFsp), macOS `nfsmount`, Linux FUSE | macOS needs no kernel extension / macFUSE. Windows installer bundles WinFsp. |
| Mobile "drive" | Android: `DocumentsProvider` (appears in Files app/pickers). iOS: in-app browser + streaming | Neither OS allows user-space FUSE. iOS needs a File Provider extension for Files-app integration; it is a separate signed extension target and is listed as roadmap, not faked. |

## Problems and solutions

1. **Bloat / RAM.** `backend/all/all.go` imports 3 backends instead of 70+ (they
   all register in `init`). Measured on this tree: Linux engine 18.9 MB,
   Windows engine with the mount driver 19.2 MB (stripped, `-trimpath`);
   the engine without the mount stack is 17.1 MB. Memory: `GOMEMLIMIT`-style soft limit
   (192 MB desktop, 96 MB mobile), `GOGC=50`, 4 transfers, 8 MB buffers.
   **The 15 MB goal was not reached**; the remainder is rclone's core
   (`fs`, `operations`, rc server, prometheus, cobra via `mountlib`). Next
   trims, in order of payoff: drop `peterh/liner` (~2 MB of unicode tables),
   stub `fs/accounting` prometheus (~1 MB), decouple `mountlib` from `cmd`.
   CI fails the build above `CORE_MAX_MB`.
2. **No manual tokens.** Desktop: a dedicated browser window (Edge/Chrome/
   Chromium/Brave in `--app` mode, throw-away profile) lets the user sign in
   on TeraBox's own page; the engine reads the HttpOnly `ndus` cookie over the
   browser's loopback DevTools socket, closes the window, deletes the profile.
   Mobile: in-app web view, cookie read from the native cookie manager.
   Storage: OS secure store (Keychain / Keystore-backed prefs / DPAPI /
   libsecret). The engine keeps remotes in memory only and never writes the
   cookie to disk. Refresh: the backend now adopts any re-issued `ndus` from
   response headers (rolling session) and notifies the app, which persists it;
   if TeraBox still rejects it, mobile re-reads the web view cookie jar in a
   hidden web view, desktop shows a one-click sign-in.
3. **Zero-config encryption.** rclone `crypt` (standard filename encryption,
   directory names encrypted, base32 names because TeraBox is case-insensitive,
   XSalsa20-Poly1305 contents). Keys come from a random 256-bit DEK:
   `Argon2id(master password)` wraps it, a 160-bit recovery key wraps it again,
   both blobs live in `Melyqon-System/vault.json` on the account so a new
   device needs only login + password. Changing the password re-wraps the DEK;
   no data is re-encrypted. **Deviation from the brief:** the vault secret is a
   password (10+ chars), not a short PIN, because the vault file is readable by
   anyone with the account and a PIN falls to offline brute force in minutes.
   Convenience unlock is "remember this device" (DEK in the OS secure store).
4. **Disk bloat / streaming.** Mount: VFS `writes` mode by default (reads
   stream through RAM; disk only for files being written, evicted ~10 min after
   upload), `vfs-cache-min-free-space` 2 GB, cache cap configurable; optional
   `full` mode for fast re-reads with a hard size cap. 16-128 MB adaptive read
   chunks and 64 MB read-ahead. In-app preview uses `/stream`, a Range-capable
   decrypting endpoint with cache off: seek anywhere, nothing touches disk.
   Android provider reads via Range and deletes its temp file after upload.
5. **iOS.** No FUSE: in-app browser, streaming playback, uploads from the share
   sheet/picker. Unsigned IPA from CI (sideload) - App Store/TestFlight needs
   a paid Apple Developer account and a signing step.
6. **Endpoint breakage.** `profile.json` (domain, user agent, app id, channel,
   client type, jsToken markers, API path overrides, extra headers, login URL,
   notice) is Ed25519-signed in CI and served from GitHub Pages. The app
   fetches it on start, verifies against the baked-in public key, rejects
   unsigned/tampered/downgraded files, caches the last good one, falls back to
   the built-in default. Anything *structural* (new request flow) still needs
   a release.

## Security notes

* Engine API: loopback only, 256-bit random bearer token per launch, Host-header
  check against DNS rebinding, method allow-list (no `config/*`, no
  `core/command`), and `fs` parameters restricted to the vault or local paths
  so the raw (unencrypted) remote and connection strings are unreachable.
* The sign-in window is a real browser: Melyqon never sees the password.
* Zero-knowledge scope: contents and names are encrypted; sizes, timestamps,
  folder depth and file counts are visible to TeraBox.
* TeraBox's undocumented web API is used. This can break or be rate-limited,
  may violate TeraBox's terms, and gives no SLA. Do not market it as a
  guaranteed storage service.

## v1.1: categories, duplicates, previews, silent refresh

**Why on-device.** File names are encrypted for the server, so categories,
search, duplicate detection and previews cannot be done server-side. They run
on the device, after decryption, which is also what keeps them zero-knowledge.

1. **Categories + search.** `melyqon/library/list` returns one flat, decrypted
   listing of the drive (path, size, time, category by extension). The app
   builds the All / Photos / Videos / Documents / Audio tabs and filename
   search from it with no extra network traffic. System folders are hidden.
2. **Duplicate check before upload.** `melyqon/upload/check` is cheap-first:
   same path + size = "already there" (instant); otherwise, only if some stored
   file has the *same size*, the local file is SHA-256 hashed and compared with
   the catalog (so renamed copies are caught); otherwise "new" with no hashing.
   `melyqon/upload/start` then streams the file into the vault while hashing it
   in the same pass (no second read). The catalog (hash, size, path, preview
   flag) is sealed with a key derived from the vault key, kept on the device
   and mirrored to `Melyqon-System/catalog.mqc` so other devices benefit.
3. **Previews without downloading originals.** After an upload the device
   makes a ~320 px JPEG (10-20 KB; Flutter's native downscaling decoder for
   photos, MediaMetadataRetriever / AVAssetImageGenerator for videos) and stores
   it in the vault as `.melyqon/t/<id>.jpg`, so rclone crypt encrypts its name
   and contents with the user's key. The app reads it through `/thumb`, which
   keeps a bounded (150 MB, LRU) cache on the device that is wiped when the
   vault locks. Grid images decode at 300 px for smooth scrolling and low RAM.
   Files uploaded before this version, or by other clients, show an icon until
   re-uploaded (generating their previews would require downloading them).
4. **Silent session refresh.** Recovery runs before any prompt: at start-up when
   the stored cookie is stale, the moment the engine reports expiry (poll every
   4 s plus immediately after a failed request), and proactively on app resume
   if the session is older than 12 h. Mobile re-reads the web view's persistent
   cookie jar in a hidden web view. Desktop keeps the sign-in browser's profile
   and re-reads cookies with an invisible browser. Only if that fails does the
   user see "sign in again", and on mobile that tap is instant because the web
   view session is still alive.

Limits: previews for desktop videos are not generated (no portable frame
extractor); desktop silent refresh needs the Chromium-family browser used for
sign-in; the library index lives in memory (fine to ~100k files).

## v1.2: storage hygiene and real downloads

* **Downloads (Android)** stream from the engine straight into the public
  `Downloads/Melyqon` folder through MediaStore, with no scratch copy and no
  share sheet; the app's own "Data" does not grow. Android 8/9 (no scoped
  storage) fall back to the app's external Downloads folder. iPhone saves to the
  app's Documents folder, which is exposed in Files > On My iPhone. Desktop uses
  the Downloads folder.
* **Cache.** `file_picker` copies every picked file into the app cache; that
  cache is now cleared on start, after each upload batch, after a skipped or
  cancelled pick, and on demand. The decrypted-preview cache is capped at 80 MB
  (LRU) and wiped when the vault locks. Settings > Storage shows the sizes,
  clears the cache, and removes downloads that older versions stored in the app.
* **Known limit.** A picked file is still copied once into the cache until its
  upload finishes (the picker API offers no zero-copy path). Uploading very many
  large videos at once therefore needs that much free space temporarily. A
  native, copy-free picker that streams content URIs into the engine is the next
  step for large batches.

## v1.3: speed pass

* **Downloads and seeking** go through `prefetchReader` (melyqon/core/fetch.go):
  ranged chunks fetched over several connections ahead of the reader, returned
  in order, retried, with the object re-resolved once if the download link
  expired. Whole-file downloads open 8 connections from the first byte (2 MB
  chunks); video/seek reads start gentle and ramp up so a player or the
  Android provider never over-fetches. In a simulation of a host that limits
  each connection to 3 MB/s, an 8 MB file goes from 2.9 to 11 MB/s (3.8x); the
  gain grows with file size. Real gains depend on how TeraBox throttles you.
* **Uploads**: 8 parallel chunks per file on desktop, 6 on mobile (was 5);
  weighted scheduling runs up to 6 small files or 2 large ones at once, because
  small files are latency-bound; the duplicate check lists each destination
  folder once instead of one API call per file.
* **Render**: the app no longer rebuilds every screen every few seconds (it
  notified listeners on each idle poll); upload/download progress repaints only
  its two cards, not the grid; whole-drive listings are decoded and parsed in a
  background isolate and filters are memoised.
* **Instant feel**: the drive listing is kept as an encrypted on-device
  snapshot, so a cold start shows every file at once and refreshes behind the
  scenes; opening a folder renders from the in-memory index and then reconciles
  with the network listing.
* **Footprint**: Android builds arm64 only by default (about half the APK; set
  repository variable `MELYQON_ANDROID_32BIT=true` for old 32-bit phones);
  unused `share_plus` removed; preview cache capped at 80 MB with an O(1) size
  counter instead of a directory walk per write.
* **Bugs fixed**: thumbnails could be deleted before they were generated;
  concurrent library refreshes could be dropped; re-unlock leaked the previous
  catalog; "old downloads" cleanup could have offered to delete iPhone
  downloads; a data race in the new reader (found by the race detector).

## v1.4: copy-free uploads, honest progress, sign-in that sticks

* **Android uploads no longer copy anything.** A native picker returns content
  URIs; the app hands the engine a detached file descriptor of each one and the
  engine reads the file straight from its source, hashing and encrypting in one
  pass. Previews are made from the URI too (BitmapFactory sampling, so even a
  50 MP photo decodes small). A foreground service keeps the process alive
  while transfers run, so backgrounding the app no longer stops a big upload.
  iPhone still goes through `file_picker`, which copies picked files to its
  temporary folder until the upload ends.
* **Progress is honest.** The old bar counted bytes *read*, which runs ahead of
  bytes *uploaded* by the chunks in flight; on a slow link it hit 100% minutes
  early and then sat there. Progress now holds those chunks back, shows speed
  and time left, shows "Finishing…" while TeraBox confirms the file, gives up
  with a clear error if the server never confirms for 10 minutes, and drops any
  job the engine no longer knows instead of leaving a stuck card.
* **Sign-in sticks.** Root causes fixed: (1) a re-issued session cookie was
  never saved if it changed before the home screen appeared, so the next launch
  used a dead cookie; it is now saved right after sign-in, whenever the engine
  has a new one, and when the app goes to the background. (2) *Any* error,
  including a slow network, used to count as "session expired" and sent the user
  back to sign-in; now only TeraBox's explicit "not logged in" does, and a slow
  network shows a retrying screen and keeps the session. (3) Android Auto Backup
  could restore the encrypted login store without its key; it is disabled.
* **Sign-in is faster and shows what it is doing.** Unlock uses one request
  instead of two (the vault file is cached between status and unlock), every
  request has a timeout, the web view shows a "Signing you in…" screen the
  moment the cookie is found, and silent refresh is bounded to about 20 s.
* **Diagnostics.** Settings > Copy diagnostics puts timings and errors (never
  secrets) on the clipboard, so "it took minutes" can be traced to the exact step.
* **Photos tab** groups by month like a camera roll.

Known limits: the source of any remaining slowness on TeraBox's side (their API
latency from your network) can only be seen in the diagnostics log. Android 13+
asks permission to show the transfer notification; transfers still run if it is
denied.
