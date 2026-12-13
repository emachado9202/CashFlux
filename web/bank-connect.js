// CashFlux bank connection page. Plaid Link is a cross-origin script and
// iframe, which the app's page cannot load: it is served with
// Cross-Origin-Embedder-Policy: require-corp. This small same-origin page is
// served without it (internal/server/http.go) and hosts Plaid Link instead.
//
// The app opens this page in a popup from the click on "Connect a bank" or
// "Fix it", with a random session id in the URL fragment (#s=<id>). The app's
// Cross-Origin-Opener-Policy cuts window.opener, so the two talk over a
// same-origin BroadcastChannel named after the session
// ("cashflux-bank-connect-<id>"). Every message also carries the session id,
// and each side ignores messages for another session.
//
//   page -> app: {type: "ready"}            when the page has loaded
//   app -> page: {type: "config", linkToken}
//   page -> app: {type: "success", publicToken, institution, institutionId,
//                 accounts: [{id, name, mask, type, subtype}]}
//   page -> app: {type: "cancel"} / {type: "failure", reason, errorCode}
//   app -> page: {type: "close"}
//
// Closing the window by hand posts "cancel". Nothing here is written to
// storage or logged; the public token only passes through to the app.
(function (root, factory) {
  const api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.CashFluxBankConnect = api;
})(typeof window === "object" ? window : globalThis, function () {
  "use strict";

  const channelPrefix = "cashflux-bank-connect-";

  function sessionFrom(hash) {
    const match = /^#s=([A-Za-z0-9_-]{16,128})$/.exec(hash || "");
    return match ? match[1] : "";
  }

  // accountsFrom keeps the account fields of Link's onSuccess metadata the
  // app may show, nothing else.
  function accountsFrom(metadata) {
    const accounts = metadata && Array.isArray(metadata.accounts) ? metadata.accounts : [];
    return accounts.map((a) => ({
      id: String((a && a.id) || ""),
      name: String((a && a.name) || ""),
      mask: String((a && a.mask) || ""),
      type: String((a && a.type) || ""),
      subtype: String((a && a.subtype) || ""),
    }));
  }

  // start wires the page. env supplies the browser pieces so tests can fake
  // them: window, BroadcastChannel, Plaid (may be undefined when the script
  // failed to load), show(state) to update the page, and close().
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
    const channel = new env.BroadcastChannel(channelPrefix + session);
    let finished = false;
    let configured = false;
    let handler = null;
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
          if (handler && typeof handler.destroy === "function") handler.destroy();
          env.show("closed");
          env.close();
        }
        return;
      }
      if (msg.type !== "config" || configured || finished) return;
      configured = true;
      const token = String(msg.linkToken || "");
      if (!token) {
        finish({ type: "failure", reason: "config" }, "failed");
        return;
      }
      if (!env.Plaid || typeof env.Plaid.create !== "function") {
        finish({ type: "failure", reason: "unavailable" }, "unavailable");
        return;
      }
      try {
        handler = env.Plaid.create({
          token,
          onLoad: () => { if (!finished) env.show("ready"); },
          onSuccess: (publicToken, metadata) => {
            const institution = (metadata && metadata.institution) || {};
            finish({
              type: "success",
              publicToken: String(publicToken || ""),
              institution: String(institution.name || ""),
              institutionId: String(institution.institution_id || ""),
              accounts: accountsFrom(metadata),
            }, "done");
          },
          onExit: (error) => {
            if (error) {
              // Plaid's error_code names the problem; its messages are left
              // out because they can echo what the person typed.
              finish({ type: "failure", reason: "plaid", errorCode: String(error.error_code || "") }, "failed");
            } else {
              finish({ type: "cancel" }, "cancelled");
            }
          },
        });
      } catch (error) {
        finish({ type: "failure", reason: "setup" }, "failed");
        return;
      }
      env.show("loading");
      handler.open();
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
      // open reopens Plaid Link from the page's own button, in case it was
      // closed or the browser wants a click.
      open: () => { if (handler && !finished) handler.open(); },
      cancel: () => {
        if (handler && typeof handler.exit === "function" && !finished) {
          // exit() runs onExit, which reports the cancel.
          handler.exit({ force: true });
          if (finished) return;
        }
        finish({ type: "cancel" }, "cancelled");
      },
    };
  }

  return { channelPrefix, sessionFrom, accountsFrom, start };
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
    Plaid: window.Plaid,
    show,
    close: () => window.close(),
  });
  if (page) {
    openButton.addEventListener("click", page.open);
    cancelButton.addEventListener("click", page.cancel);
  }
})();
