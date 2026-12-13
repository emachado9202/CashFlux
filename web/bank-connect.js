// CashFlux bank connection page. Teller Connect is a cross-origin script and
// iframe, which the app's page cannot load: it is served with
// Cross-Origin-Embedder-Policy: require-corp. This small same-origin page is
// served without it (internal/server/http.go) and hosts Teller Connect instead.
//
// The app opens this page in a popup from the click on "Connect a bank" or
// "Fix it", with a random session id in the URL fragment (#s=<id>). The app's
// Cross-Origin-Opener-Policy cuts window.opener, so the two talk over a
// same-origin BroadcastChannel. Every message carries the session id, and each
// side ignores messages for another session (another tab's attempt).
//
//   page -> app: {type: "ready"}            when the page has loaded
//   app -> page: {type: "config", applicationId, environment, nonce, enrollmentId}
//   page -> app: {type: "success", accessToken, userId, enrollmentId,
//                 institution, signatures, nonce}
//   page -> app: {type: "cancel"} / {type: "failure", reason}
//   app -> page: {type: "close"}
//
// Nothing here is written to storage or logged.
(function (root, factory) {
  const api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.CashFluxBankConnect = api;
})(typeof window === "object" ? window : globalThis, function () {
  "use strict";

  const channelName = "cashflux-bank-connect";

  // The products the bank feed reads: transactions and balances.
  const products = ["transactions", "balance"];

  function sessionFrom(hash) {
    const match = /^#s=([A-Za-z0-9_-]{16,128})$/.exec(hash || "");
    return match ? match[1] : "";
  }

  // start wires the page. env supplies the browser pieces so tests can fake
  // them: window, BroadcastChannel, TellerConnect (may be undefined when the
  // script failed to load), show(state) to update the page, and close().
  function start(env) {
    const session = sessionFrom(env.window.location.hash);
    if (!session) {
      env.show("invalid");
      return null;
    }
    if (typeof env.BroadcastChannel !== "function") {
      env.show("unavailable");
      return null;
    }
    const channel = new env.BroadcastChannel(channelName);
    let finished = false;
    let configured = false;
    let initialized = false;
    let connect = null;
    const post = (msg) => channel.postMessage(Object.assign({ session }, msg));
    const finish = (msg, state) => {
      if (finished) return;
      finished = true;
      post(msg);
      env.show(state);
      channel.close();
      env.close();
    };

    channel.onmessage = (event) => {
      const msg = event && event.data;
      if (!msg || typeof msg !== "object" || msg.session !== session) return;
      if (msg.type === "close") {
        if (!finished) {
          finished = true;
          channel.close();
          env.show("closed");
          env.close();
        }
        return;
      }
      if (msg.type !== "config" || configured || finished) return;
      configured = true;
      if (typeof env.TellerConnect !== "object" || !env.TellerConnect || typeof env.TellerConnect.setup !== "function") {
        finish({ type: "failure", reason: "unavailable" }, "unavailable");
        return;
      }
      const nonce = String(msg.nonce || "");
      const options = {
        applicationId: String(msg.applicationId || ""),
        products: products.slice(),
        selectAccount: "disabled",
        nonce,
        onInit: () => {
          initialized = true;
          env.show("ready");
          if (connect && !finished) connect.open();
        },
        onSuccess: (enrollment) => {
          const e = enrollment || {};
          finish({
            type: "success",
            nonce,
            accessToken: String(e.accessToken || ""),
            userId: String((e.user && e.user.id) || ""),
            enrollmentId: String((e.enrollment && e.enrollment.id) || ""),
            institution: String((e.enrollment && e.enrollment.institution && e.enrollment.institution.name) || ""),
            signatures: Array.isArray(e.signatures) ? e.signatures.map(String) : [],
          }, "done");
        },
        onExit: () => finish({ type: "cancel" }, "cancelled"),
        onFailure: () => finish({ type: "failure", reason: "teller" }, "failed"),
      };
      if (msg.environment) options.environment = String(msg.environment);
      if (msg.enrollmentId) options.enrollmentId = String(msg.enrollmentId);
      try {
        connect = env.TellerConnect.setup(options);
      } catch (error) {
        finish({ type: "failure", reason: "setup" }, "failed");
        return;
      }
      if (initialized) {
        // Teller Connect finished loading before setup returned.
        connect.open();
      } else {
        env.show("loading");
      }
    };

    // Closing the popup by hand, or navigating it away, counts as cancelling.
    env.window.addEventListener("pagehide", () => {
      if (!finished) {
        finished = true;
        post({ type: "cancel" });
        channel.close();
      }
    });

    post({ type: "ready" });
    env.show("waiting");
    return {
      session,
      // open reopens Teller Connect from the page's own button, in case the
      // browser would not show it without a click.
      open: () => { if (connect && !finished) connect.open(); },
      cancel: () => finish({ type: "cancel" }, "cancelled"),
    };
  }

  return { channelName, products, sessionFrom, start };
});

// Browser wiring: only when loaded by bank-connect.html.
(function () {
  "use strict";
  if (typeof window !== "object" || typeof document !== "object" || !document.getElementById("bank-connect")) return;
  const status = document.getElementById("status");
  const openButton = document.getElementById("open");
  const cancelButton = document.getElementById("cancel");
  const messages = {
    invalid: "This window was not opened by CashFlux. Close it and choose Connect a bank in CashFlux.",
    waiting: "Getting your secure bank connection ready…",
    loading: "Opening your bank's sign-in…",
    ready: "Follow the steps to sign in to your bank. If nothing appears, choose Open bank sign-in.",
    unavailable: "Your bank's sign-in could not load. Check your connection, then try again from CashFlux.",
    failed: "The bank connection didn't finish. You can close this window and try again from CashFlux.",
    cancelled: "Cancelled. You can close this window.",
    closed: "You can close this window.",
    done: "Your bank is connected. You can close this window.",
  };
  const show = (state) => {
    status.textContent = messages[state] || messages.waiting;
    openButton.hidden = state !== "ready" && state !== "loading";
    cancelButton.hidden = !(state === "waiting" || state === "ready" || state === "loading");
  };
  const page = window.CashFluxBankConnect.start({
    window,
    BroadcastChannel: window.BroadcastChannel,
    TellerConnect: window.TellerConnect,
    show,
    close: () => window.close(),
  });
  if (page) {
    openButton.addEventListener("click", page.open);
    cancelButton.addEventListener("click", page.cancel);
  }
})();
