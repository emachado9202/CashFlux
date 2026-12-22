// CashFlux desktop — Electron main process.
//
// Wraps the existing local-first web/ build as a native desktop app: no separate
// UI codebase, the production WASM bundle is the renderer payload (§5.1). The app
// is fully offline — everything is served from the bundled web/ directory.
//
// web/ is served through a privileged app:// scheme rather than file://. The page
// sets <base href="/">, so over file:// every asset (./wasm_exec.js, ./bin/main.wasm)
// resolved to the root of the disk; file:// also has no fetch() and no streaming
// WebAssembly compile. app://cashflux/ gives the page a real origin and root.
const { app, BrowserWindow, Menu, net, protocol, session, shell } = require("electron");
const fs = require("fs");
const path = require("path");
const { pathToFileURL } = require("url");

const SCHEME = "app";
const HOST = "cashflux";
const APP_URL = `${SCHEME}://${HOST}/`;

protocol.registerSchemesAsPrivileged([
  {
    scheme: SCHEME,
    privileges: { standard: true, secure: true, supportFetchAPI: true, corsEnabled: true, stream: true },
  },
]);

// Content types the renderer needs exactly: instantiateStreaming refuses wasm
// that is not served as application/wasm.
const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".mjs": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".json": "application/json",
  ".webmanifest": "application/manifest+json",
  ".wasm": "application/wasm",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".ico": "image/x-icon",
  ".woff2": "font/woff2",
  ".mp3": "audio/mpeg",
  ".ogg": "audio/ogg",
};

// The renderer payload is the repo's production web/ build. When packaged,
// electron-builder copies ../web into resources/web (see package.json
// extraResources); in dev it's one level up from desktop/.
function webDir() {
  return app.isPackaged
    ? path.join(process.resourcesPath, "web")
    : path.join(__dirname, "..", "web");
}

// A personal build can point the shell at a CashFlux server instead of the
// bundled files: the server then supplies the app, sign-in, sync and updates,
// exactly as in a browser tab. The address comes from CASHFLUX_SERVER_URL or from
// desktop-config.json ({"serverURL": "https://..."}), which is git-ignored and
// packaged only when present. Plain http is accepted for localhost only.
function serverURL() {
  let raw = process.env.CASHFLUX_SERVER_URL;
  if (!raw) {
    try {
      raw = JSON.parse(fs.readFileSync(path.join(__dirname, "desktop-config.json"), "utf8")).serverURL;
    } catch {
      return null;
    }
  }
  if (!raw) return null;
  const url = new URL(raw);
  const local = url.hostname === "localhost" || url.hostname === "127.0.0.1";
  if (url.protocol !== "https:" && !(url.protocol === "http:" && local)) {
    throw new Error(`CashFlux server must use https: ${raw}`);
  }
  return url;
}

// Serves web/ for app://cashflux/. A path outside web/ is refused, and a route
// with no file behind it (an SPA deep link such as /p/taxes) gets index.html.
function serveWeb() {
  const root = path.resolve(webDir());
  protocol.handle(SCHEME, async (request) => {
    const url = new URL(request.url);
    if (url.host !== HOST) return new Response("Not found", { status: 404 });
    let pathname;
    try {
      pathname = decodeURIComponent(url.pathname);
    } catch {
      return new Response("Bad request", { status: 400 });
    }
    let file = path.resolve(root, "." + pathname);
    if (file !== root && !file.startsWith(root + path.sep)) {
      return new Response("Forbidden", { status: 403 });
    }
    let stat = await fs.promises.stat(file).catch(() => null);
    if (stat && stat.isDirectory()) {
      file = path.join(file, "index.html");
      stat = await fs.promises.stat(file).catch(() => null);
    }
    if (!stat) {
      if (path.extname(url.pathname)) return new Response("Not found", { status: 404 });
      file = path.join(root, "index.html");
    }
    const response = await net.fetch(pathToFileURL(file).toString());
    const type = MIME[path.extname(file).toLowerCase()];
    if (!type) return response;
    return new Response(response.body, {
      status: response.status,
      // The page brings its own Content-Security-Policy in a meta tag. The header adds
      // the one rule a meta tag cannot carry, as the CashFlux server does.
      headers: { "Content-Type": type, "Content-Security-Policy": "frame-ancestors 'none'" },
    });
  });
}

// Whether an address belongs to the app. Comparing URL.origin is not enough: it is the
// string "null" for app://, and equally for file:, data: and every other custom scheme.
function sameApp(url, startURL) {
  if (!URL.canParse(url)) return false;
  const a = new URL(url);
  const b = new URL(startURL);
  return a.protocol === b.protocol && a.host === b.host;
}

function createWindow(startURL) {
  const win = new BrowserWindow({
    width: 1280,
    height: 860,
    minWidth: 720,
    minHeight: 560,
    backgroundColor: "#0e0e0f", // matches the app's dark base so there's no white flash
    title: "CashFlux",
    icon: path.join(__dirname, "icon.png"),
    webPreferences: {
      preload: path.join(__dirname, "preload.js"),
      contextIsolation: true,
      nodeIntegration: false,
      // The WASM app needs no Node access; keep the renderer sandboxed.
      sandbox: true,
    },
  });

  win.loadURL(startURL);

  // The app's own origin stays in the window; any other web page opens in the
  // user's browser.
  const openOutside = (url) => {
    if (/^https?:/.test(url)) shell.openExternal(url);
  };
  win.webContents.setWindowOpenHandler(({ url }) => {
    // Stored documents open as blob: addresses, which carry the app's own origin.
    if (sameApp(url.replace(/^blob:/, ""), startURL)) return { action: "allow" };
    openOutside(url);
    return { action: "deny" };
  });
  // A redirect can leave the app's origin just as a link can. Only this window is held
  // to that: sign-in and bank connection run in popups that must reach other sites.
  for (const event of ["will-navigate", "will-redirect"]) {
    win.webContents.on(event, (details, url) => {
      if (sameApp(url, startURL)) return;
      details.preventDefault();
      openOutside(url);
    });
  }

  return win;
}

// What the app uses: notifications, copying to the clipboard, dictating to the
// assistant (audio only), and asking for storage that is not evicted. Everything else
// (camera, location, reading the clipboard, USB, screen capture...) is refused, and all
// of it to any origin but the app's own. Electron grants every request by default.
const PERMISSIONS = new Set(["notifications", "clipboard-sanitized-write", "persistent-storage", "media"]);

function restrictPermissions(startURL) {
  const allowed = (permission, origin, mediaTypes) => {
    if (!PERMISSIONS.has(permission) || !sameApp(origin, startURL)) return false;
    return permission !== "media" || (mediaTypes.length > 0 && mediaTypes.every((type) => type === "audio"));
  };
  session.defaultSession.setPermissionRequestHandler((_contents, permission, callback, details) => {
    callback(allowed(permission, details.securityOrigin || details.requestingUrl, details.mediaTypes || []));
  });
  session.defaultSession.setPermissionCheckHandler((_contents, permission, origin, details) =>
    allowed(permission, origin, [details.mediaType])
  );
}

// Minimal native menu: app/edit/view/window, plus a link to the changelog. Keeps
// platform-standard shortcuts (copy/paste/zoom/devtools) without bespoke chrome.
function buildMenu() {
  const isMac = process.platform === "darwin";
  const template = [
    ...(isMac ? [{ role: "appMenu" }] : []),
    { role: "fileMenu" },
    { role: "editMenu" },
    { role: "viewMenu" },
    { role: "windowMenu" },
    {
      role: "help",
      submenu: [
        {
          label: "CashFlux Changelog",
          click: () =>
            shell.openExternal(
              "https://github.com/monstercameron/CashFlux/blob/main/CHANGELOG.md"
            ),
        },
      ],
    },
  ];
  Menu.setApplicationMenu(Menu.buildFromTemplate(template));
}

app.whenReady().then(() => {
  const server = serverURL();
  let startURL = APP_URL;
  if (server) {
    startURL = server.toString();
  } else {
    serveWeb();
  }
  restrictPermissions(startURL);
  buildMenu();
  createWindow(startURL);

  app.on("activate", () => {
    if (BrowserWindow.getAllWindows().length === 0) createWindow(startURL);
  });
});

app.on("window-all-closed", () => {
  if (process.platform !== "darwin") app.quit();
});
