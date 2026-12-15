# Build, secrets, operations

## One-time setup (5 minutes)

1. Push the repo to GitHub.
2. Generate the profile signing key once, locally:
   `go run ./tools/profilesign gen`
   * Secret  `MELYQON_PROFILE_SIGNING_KEY` = PRIVATE value
   * Variable `MELYQON_PROFILE_PUBLIC_KEY` = PUBLIC value
3. Settings -> Pages -> Source: GitHub Actions. Run **Publish remote profile**
   once, then set Variable `MELYQON_PROFILE_URL` to
   `https://<owner>.github.io/<repo>/profile.json`.
4. Tag a release: `git tag v1.0.0 && git push --tags` (or run **Build all** manually).
   Artifacts appear on the run page; tags also create a GitHub Release.

## Patching TeraBox changes without an app update

Edit `remote-config/profile.json`, **increase `version`**, push. CI signs and
publishes; installed apps pick it up on next start. Example: the login check
moved -> `"paths": {"/api/check/login": "/api/check/login2"}`.

## Known limits

* Everything here was compiled and unit-tested for the Go side (see below).
  The Flutter/Kotlin/Swift/Inno/AppImage steps could not be run in the authoring
  environment; expect to iterate once on the first CI run.
* iOS IPA is unsigned. Sideload with AltStore/Sideloadly or add signing secrets.
* Android APK is debug-signed unless you add a release keystore.
* macOS app is ad-hoc signed; users right-click -> Open the first time unless you
  add an Apple Developer ID. Notarisation needs a paid account.
* Linux sign-in and mount need a Chromium-family browser and `fusermount3`;
  secure storage needs libsecret + a keyring.
* Desktop silent re-login is not possible once TeraBox expires the session;
  the user clicks "Sign in" once.
* TeraBox file names are limited to 255 bytes; encrypted names are ~1.6x
  longer, so plain names over ~140 characters fail.
* Android Files-app provider works while the app has the vault unlocked.
* No auto-start/tray, no selective sync, no sharing links yet.

## Go engine local tests
`go test ./melyqon/...` (needs only the repo's normal modules).
