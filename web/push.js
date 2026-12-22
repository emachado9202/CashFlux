// SPDX-License-Identifier: MIT
//
// Push notifications, the page's half: asks the browser what this device can
// do, subscribes it and unsubscribes it. The wasm app decides when
// (internal/app/push_device.go); the service worker shows what arrives
// (sw.js, "push").
//
// Every function resolves to a plain object and never rejects, so the app
// reads one result instead of handling a browser's many failure shapes.
(function () {
  "use strict";

  function b64url(buffer) {
    if (!buffer) return "";
    var bytes = new Uint8Array(buffer), s = "";
    for (var i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]);
    return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  function fromB64url(text) {
    var s = atob(String(text).replace(/-/g, "+").replace(/_/g, "/"));
    var out = new Uint8Array(s.length);
    for (var i = 0; i < s.length; i++) out[i] = s.charCodeAt(i);
    return out;
  }

  function standalone() {
    return navigator.standalone === true ||
      (window.matchMedia && window.matchMedia("(display-mode: standalone)").matches);
  }

  // An iPad reports itself as a Mac; the touch points give it away.
  function appleMobile() {
    return /iPhone|iPad|iPod/.test(navigator.userAgent) ||
      (/Macintosh/.test(navigator.userAgent) && navigator.maxTouchPoints > 1);
  }

  // The desktop app has the browser's push objects but no push service
  // behind them, so subscribing there can only fail.
  function supported() {
    return "serviceWorker" in navigator && "PushManager" in window && "Notification" in window &&
      !/Electron/.test(navigator.userAgent);
  }

  // The registration index.html made. `ready` never settles on a page with
  // no worker, so it is raced against a short wait.
  function registration() {
    if (window.__cashfluxSWRegistration) return Promise.resolve(window.__cashfluxSWRegistration);
    return Promise.race([
      navigator.serviceWorker.ready,
      new Promise(function (resolve) { setTimeout(function () { resolve(null); }, 4000); }),
    ]);
  }

  function describe(sub) {
    var out = {
      supported: supported(),
      needsInstall: appleMobile() && !standalone(),
      permission: "Notification" in window ? Notification.permission : "denied",
      endpoint: "", p256dh: "", auth: "", key: "", error: "",
    };
    if (sub) {
      out.endpoint = sub.endpoint || "";
      out.p256dh = b64url(sub.getKey("p256dh"));
      out.auth = b64url(sub.getKey("auth"));
      out.key = b64url(sub.options && sub.options.applicationServerKey);
    }
    return out;
  }

  function failed(error) {
    var out = describe(null);
    out.error = String((error && error.message) || error || "failed");
    return out;
  }

  function current() {
    if (!supported()) return Promise.resolve(null);
    return registration().then(function (reg) {
      return reg ? reg.pushManager.getSubscription() : null;
    });
  }

  // state reports what this device can do and its subscription, if any.
  function state() {
    return current().then(describe, failed);
  }

  // enable asks for permission and subscribes with the server's key. It must
  // be called straight from a tap: Safari refuses a permission request that
  // does not come from one. A subscription made with another key is replaced.
  function enable(publicKey) {
    if (!supported()) return Promise.resolve(describe(null));
    var asked;
    try {
      asked = Notification.requestPermission();
    } catch (e) {
      return Promise.resolve(failed(e));
    }
    return Promise.resolve(asked).then(function (permission) {
      if ((permission || Notification.permission) !== "granted") return describe(null);
      return registration().then(function (reg) {
        if (!reg) return failed("no service worker");
        return reg.pushManager.getSubscription().then(function (sub) {
          if (sub && b64url(sub.options && sub.options.applicationServerKey) === publicKey) return sub;
          return (sub ? sub.unsubscribe() : Promise.resolve()).then(function () {
            return reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: fromB64url(publicKey) });
          });
        }).then(describe);
      });
    }).catch(failed);
  }

  // disable ends this device's subscription. The result's endpoint is the one
  // that was removed, so the app can tell the server.
  function disable() {
    return current().then(function (sub) {
      if (!sub) return describe(null);
      var endpoint = sub.endpoint || "";
      return sub.unsubscribe().then(function () {
        var out = describe(null);
        out.endpoint = endpoint;
        return out;
      });
    }).catch(failed);
  }

  window.cashfluxPush = { state: state, enable: enable, disable: disable };
})();
