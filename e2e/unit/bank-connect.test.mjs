import test from "node:test";
import assert from "node:assert/strict";
import bank from "../../web/bank-connect.js";

const session = "abcdefghijklmnop1234";

// fixture fakes the browser around the page: one shared bus stands in for
// BroadcastChannel, and the app side reads what the page posts.
function fixture({ teller = "ok", hash = `#s=${session}` } = {}) {
  const bus = new Set();
  class Channel {
    constructor(name) { this.name = name; this.closed = false; bus.add(this); }
    postMessage(data) {
      for (const other of bus) if (other !== this && !other.closed && other.name === this.name && other.onmessage) other.onmessage({ data });
    }
    close() { this.closed = true; bus.delete(this); }
  }
  const app = new Channel(bank.channelName);
  const received = [];
  app.onmessage = (event) => received.push(event.data);
  const listeners = {};
  const states = [];
  let closed = 0;
  let opened = 0;
  let setupOptions = null;
  const TellerConnect = teller === "missing" ? undefined : {
    setup(options) {
      setupOptions = options;
      if (teller === "throws") throw new Error("bad options");
      return { open: () => { opened++; } };
    },
  };
  const page = bank.start({
    window: { location: { hash }, addEventListener: (name, fn) => { listeners[name] = fn; } },
    BroadcastChannel: Channel,
    TellerConnect,
    show: (state) => states.push(state),
    close: () => { closed++; },
  });
  const send = (msg) => app.postMessage(Object.assign({ session }, msg));
  return { page, app, received, listeners, states, send,
    get closed() { return closed; }, get opened() { return opened; }, get options() { return setupOptions; } };
}

const config = { type: "config", applicationId: "app_1", environment: "sandbox", nonce: "n1" };

test("the page announces itself and opens Teller Connect with the app's settings", () => {
  const f = fixture();
  assert.deepEqual(f.received, [{ session, type: "ready" }]);
  f.send({ ...config, enrollmentId: "enr_9" });
  assert.equal(f.options.applicationId, "app_1");
  assert.equal(f.options.environment, "sandbox");
  assert.equal(f.options.nonce, "n1");
  assert.equal(f.options.enrollmentId, "enr_9");
  assert.equal(f.options.selectAccount, "disabled");
  assert.deepEqual(f.options.products, ["transactions", "balance"]);
  f.options.onInit();
  assert.equal(f.opened, 1);
  // A second config (another reply) does not set Teller Connect up twice.
  f.send(config);
  assert.equal(f.opened, 1);
});

test("a new connection leaves enrollmentId out", () => {
  const f = fixture();
  f.send(config);
  assert.equal("enrollmentId" in f.options, false);
});

test("success posts exactly what the server needs, then closes", () => {
  const f = fixture();
  f.send(config);
  f.options.onSuccess({
    accessToken: "token_1", user: { id: "usr_1" },
    enrollment: { id: "enr_1", institution: { name: "Chase" } }, signatures: ["sig1", "sig2"],
  });
  assert.deepEqual(f.received.at(-1), {
    session, type: "success", nonce: "n1", accessToken: "token_1", userId: "usr_1",
    enrollmentId: "enr_1", institution: "Chase", signatures: ["sig1", "sig2"],
  });
  assert.equal(f.closed, 1);
  // Closing the window afterwards is not a cancel.
  f.listeners.pagehide();
  assert.equal(f.received.filter((m) => m.type === "cancel").length, 0);
});

test("exit, failure and closing the window by hand each post one cancel or failure", () => {
  const exit = fixture();
  exit.send(config);
  exit.options.onExit();
  assert.deepEqual(exit.received.at(-1), { session, type: "cancel" });

  const failure = fixture();
  failure.send(config);
  failure.options.onFailure({ type: "payee", code: "x", message: "y" });
  assert.deepEqual(failure.received.at(-1), { session, type: "failure", reason: "teller" });

  const closedByHand = fixture();
  closedByHand.listeners.pagehide();
  assert.deepEqual(closedByHand.received.at(-1), { session, type: "cancel" });
});

test("messages for another session are ignored", () => {
  const f = fixture();
  f.app.postMessage({ ...config, session: "someone-elses-attempt" });
  assert.equal(f.options, null);
  f.app.postMessage({ type: "close", session: "someone-elses-attempt" });
  assert.equal(f.closed, 0);
});

test("the app can close the page", () => {
  const f = fixture();
  f.send({ type: "close" });
  assert.equal(f.closed, 1);
  assert.equal(f.states.at(-1), "closed");
});

test("a Teller script that did not load or would not start reports a failure", () => {
  const missing = fixture({ teller: "missing" });
  missing.send(config);
  assert.deepEqual(missing.received.at(-1), { session, type: "failure", reason: "unavailable" });

  const throws = fixture({ teller: "throws" });
  throws.send(config);
  assert.deepEqual(throws.received.at(-1), { session, type: "failure", reason: "setup" });
});

test("a page opened without a valid session does nothing", () => {
  for (const hash of ["", "#s=short", "#s=has spaces in it!!", "#x=abcdefghijklmnop1234"]) {
    const f = fixture({ hash });
    assert.equal(f.page, null);
    assert.deepEqual(f.received, []);
    assert.equal(f.states.at(-1), "invalid");
  }
});
