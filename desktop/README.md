# CashFlux Desktop (Electron)

A native desktop wrapper around the existing local-first `web/` WASM build. There
is **no separate UI codebase** — the production `web/` directory is the renderer
payload, so the desktop app matches the web/PWA experience exactly and runs fully
offline.

## Architecture
- `main.js` — Electron main process: creates the `BrowserWindow`, loads
  `web/index.html` (dev: `../web`; packaged: bundled `resources/web`), sets a
  minimal native menu, and routes external links to the system browser.
- `preload.js` — sandboxed bridge that exposes only `window.cashfluxDesktop`
  (`isDesktop`, `platform`) so the renderer can hide PWA install prompts in-app.
- `package.json` — Electron + `electron-builder` config with per-OS targets.

## Develop / run
```bash
cd desktop
npm install
npm start          # rebuilds main.wasm from Go source, then launches Electron
```
`npm start` runs `build:wasm` first (`GOOS=js GOARCH=wasm go build`), so the
desktop renderer always uses a fresh build of the same Go source — never a
hand-copied artifact.

## Package installers
```bash
npm run dist        # current OS
npm run dist:win    # Windows NSIS installer
npm run dist:mac    # macOS .dmg
npm run dist:linux  # Linux AppImage + .deb
```
Each `dist` script rebuilds the wasm first, then runs `electron-builder` with the
config in `package.json` → `build`. macOS targets must be built on macOS.

## Open a CashFlux server instead of the bundled app
A personal build can open your own CashFlux server, so the desktop app signs in,
syncs and updates exactly like a browser tab on that server:

```bash
cd desktop
echo '{ "serverURL": "https://cash.example.com" }' > desktop-config.json   # git-ignored
npm run dist:mac:server   # universal .app (Apple silicon + Intel), without the bundled web/
```
`CASHFLUX_SERVER_URL` overrides the file at launch. Only `https` is accepted (plain
`http` for localhost). Pages on other sites open in your browser.

Without an Apple Developer ID the build is unsigned. Sign it ad hoc with
`codesign --force --deep --sign - dist/mac-universal/CashFlux.app`; on another Mac
run `xattr -dr com.apple.quarantine /Applications/CashFlux.app` once after copying.

## Remaining
- **Verify** — install + launch the produced artifact on each OS and confirm
  offline load + PWA parity (requires the Electron/`electron-builder` toolchain).
