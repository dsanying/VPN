# Release Guide

[简体中文](RELEASE.md) · **English**

This document describes how to ship a new ShadowVPN release. The single trigger for a release is **pushing a `v*` tag**: CI (`.github/workflows/release.yml`) then builds all platform artifacts and creates the GitHub Release automatically. Before pushing the tag, native acceptance evidence for the current commit must already exist (run the same workflow via `workflow_dispatch` to produce candidate artifacts, then collect them into `artifacts/client-platform-evidence.json`; see the platform/release spec). Local full packaging is for verification / offline builds only and is not part of the release path.

## Prerequisites

1. **Push access** to the repo (to push tags to `origin`).
2. **Node.js 26** — match CI (`actions/setup-node@v7`, `node-version: 26`) to avoid local/CI drift.
3. **GitHub CLI (optional)** — only for manually inspecting/editing a published Release. The standard flow lets CI create the Release with the built-in `GITHUB_TOKEN`; no local `gh` is required.
4. **Go (only for building the helper locally)** — `build:helper` compiles the macOS/Windows privileged helper on the fly (the binaries are not committed). CI installs Go on the mac/win runners automatically; you only need Go locally when running `npm run dist:mac` / `dist:win`.

## Release flow (standard: push a tag to trigger CI)

1. **Bump the version**

   Edit `version` in `package.json` (e.g. `0.4.1`):
   ```json
   { "version": "0.4.2" }
   ```

2. **Commit and push**
   ```bash
   git add package.json
   git commit -m "chore: bump version to 0.4.2"
   git push
   ```

3. **Push the release tag**

   Create and push the `v{version}` tag (read from `package.json`) to trigger CI:
   ```bash
   npm run release:tag            # create and push vX.Y.Z
   npm run release:tag -- -u      # force-update if the remote tag already exists (delete old, re-push)
   npm run release:tag -- -y -u   # skip confirmation + force-update
   ```
   The script (`scripts/push-release.js`) checks the working tree is clean, whether the local/remote tag already exists, and — after confirmation — creates and pushes the tag. **It only pushes the tag**; building and publishing are done entirely by CI.

4. **CI builds and publishes automatically**

   On a `v*` tag push, `release.yml`:
   - runs `npm run package:<platform>` in parallel on `windows-2022` / `macos-15` / `ubuntu-latest` (ubuntu covers both Linux desktop and Android);
   - fetches the core and dashboard at build time (see "Build-time external artifacts"); on macOS it also packs both the arm64 and x64 `.app` into DMGs; Linux produces AppImage + deb and verifies the shipped artifact under Xvfb;
   - collects each platform's artifacts, generates Release Notes, and creates the GitHub Release via `softprops/action-gh-release`, uploading all installers.

5. **Verify the Release**

   Open the repo's Releases page and confirm the version and all platform artifacts are present — in particular both mac arm64 and x64 (one of them has historically gone missing).

## Local full packaging (optional: verify / offline build, no release)

```bash
npm run release:prepare   # = fetch:core + fetch:cronet + fetch:dashboard + build + package:all (win+mac+linux)
# or per platform:
npm run dist:win          # Windows (nsis + portable, x64)
npm run dist:mac          # macOS (arm64 + x64)
npm run dist:linux        # Linux (AppImage + deb, x64)
```
`dist:*` passes `--publish never`: it only produces local packages and uploads nothing. Output lands in `dist-package/`.

## Build-time external artifacts (not committed, fetched at build time)

The core and dashboard are **no longer committed to the repo**; they are fetched at build time from the official Release with SHA verification (slims the repo, prevents bloat):

| Script | Fetches |
|--------|---------|
| `fetch:core` | sing-box core (`coreArchiveSha256` verifies the archive == official release digest, zero post-processing) |
| `fetch:cronet` | cronet library (dlopen external lib on Windows/Linux; statically linked on macOS, not needed) |
| `fetch:dashboard` | clash dashboard static assets |

`package:*` / `dist:*` already chain the matching fetch steps. To change the core version: edit `bundledCoreVersion` + `coreArchiveSha256` (the archive's SHA256, which equals the official release asset digest) in `src/shared/core-manifest.json`, then re-run `fetch:core --force`.

## Update metadata verification

Update checks read the GitHub Releases API directly; if the API fails, the client falls back to the official Release page. Trusted asset identity and SHA-256 digests are accepted only from official publisher metadata, and downloaded installers are verified against the same digest. Mirrors such as gh-proxy are byte-transport candidates only and can never supply a trusted digest.

## Android keystore backup and recovery

The Android release keystore must have a local backup outside the repository. The `SHADOW_ANDROID_KEYSTORE_BASE64` secret used by CI is write-only and cannot be exported back to the original file; storing only the secret is not a recoverable backup. Never commit the keystore, alias, or passwords to the repository.

- **Generate** (only when creating the release key for the first time):
  ```bash
  keytool -genkeypair -v -keystore release.jks -alias shadowvpn \
    -keyalg RSA -keysize 4096 -validity 10000 -storepass <store password> -keypass <same password>
  ```
- **Back up**: copy the original `release.jks` to at least two encrypted backup locations outside the repository (for example, an encrypted disk or a password-manager attachment), and store the alias and the store password as separate secret entries (PKCS12 key password equals the store password — there is no independent key password). Use the output of `base64 < release.jks` to create or update the `SHADOW_ANDROID_KEYSTORE_BASE64` secret.
- **Field-proven constraints** (verified during the 2026-12 rebuild): modern keytool produces PKCS12 by default — **the key password must equal the store password** (PKCS12 does not support distinct passwords; keytool silently ignores `-keypass`, and CI signing fails outright when they differ). `SHADOW_ANDROID_KEYSTORE_BASE64` must be **single-line** base64 (macOS `base64` wraps at 76 columns; pipe through `| tr -d '\n'` — the CI validation regex rejects newlines).
- **Restore**: retrieve `release.jks` from the backup, verify the alias and passwords locally with `keytool -list -keystore release.jks`, then set the repository-external `SHADOW_ANDROID_KEYSTORE` path plus `SHADOW_ANDROID_KEY_ALIAS` and `SHADOW_ANDROID_STORE_PASSWORD`. If CI needs the secret again, regenerate the base64 value from that file. If the keystore is lost, upgrade packages for the same application identity can no longer be signed; the application identity must change for a new release.

## Artifacts

| Platform | Artifacts | Arch |
|----------|-----------|------|
| Windows | NSIS installer + portable | x64 |
| macOS | DMG | arm64, x64 |
| Linux | AppImage, deb | x64 |
| Android | signed APK | arm64 |

> The privileged helper binary is compiled by `build:helper` (Go) into the mac/win/linux packages; CI installs Go on every runner. Missing Go → "helper binary missing" at install time.

## Versioning

Follow [Semantic Versioning](https://semver.org/):

- **MAJOR** — incompatible changes
- **MINOR** — backward-compatible features
- **PATCH** — backward-compatible fixes

Tags look like `v0.4.2` (`push-release.js` adds the `v` prefix automatically — do not put `v` in the `version` field).

## Troubleshooting

| Problem | Fix |
|---------|-----|
| Remote tag already exists | `npm run release:tag -- -u` to force-update, or bump `package.json` and re-release |
| Release missing a mac arch | The CI "Create DMG" step emits `::error::` for a missing arch; check that `package:mac`'s `electron-builder --arm64 --x64` produced both architectures |
| "Helper binary missing" at install | Go was absent when packaging that platform → install Go and repackage (CI installs it automatically; local `dist:mac`/`dist:win` needs Go) |
| Build fails | `npm ci` to reinstall; ensure network access (`fetch:core`/`fetch:cronet`/`fetch:dashboard` reach the official Release); check CI logs per platform |

## CI/CD

- **`.github/workflows/ci.yml`** — build and test verification on branch pushes; **`.github/workflows/package.yml`** — packaging smoke tests.
- **`.github/workflows/release.yml`** — packages all platforms + auto-creates the Release on a `v*` tag push.
- Env: CI uses the built-in `GITHUB_TOKEN` (`permissions: contents: write`) to create the Release; the electron binary is pulled via an npmmirror mirror for speed.
- To change CI: edit the files under `.github/workflows/`.

## References

- [Electron Builder docs](https://www.electron.build/)
- [softprops/action-gh-release](https://github.com/softprops/action-gh-release)
- [GitHub Actions docs](https://docs.github.com/en/actions)
- [Semantic Versioning](https://semver.org/)
