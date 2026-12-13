import test from "node:test";
import assert from "node:assert/strict";
import bank from "../../web/bank-connect.js";

const session = "abcdefghijklmnop1234";

// fixture fakes the browser around the page: one shared bus stands in for
// BroadcastChannel, and the app side reads what the page posts.
function fixture({ plaid = "ok", hash = `#s=${session}` } = {}) {
  const bus = new Set();
  class Channel {
    constructor(name) { this.name = name; this.closed = false; bus.add(this); }
    postMessage(data) {
      for (const other of bus) if (other !== this && !other.closed && other.name === this.name && other.onmessage) other.onmessage({ data });
    }
    close() { this.closed = true; bus.delete(this); }
  }
  const app = new Channel(bank.channelPrefix + session);
  const received = [];
  app.onmessage = (event) => received.push(event.data);
  const listeners = {};
  const states = [];
  let closed = 0;
  let opened = 0;
  let destroyed = 0;
  let createOptions = null;
  const Plaid = plaid === "missing" ? undefined : {
    create(options) {
      createOptions = options;
      if (plaid === "throws") throw new Error("bad token");
      return {
        open: () => { opened++; },
        exit: () => { options.onExit(null, {}); },
        destroy: () => { destroyed++; },
      };
    },
  };
  const page = bank.start({
    window: { location: { hash }, addEventListener: (name, fn) => { listeners[name] = fn; } },
    BroadcastChannel: Channel,
    Plaid,
    show: (state) => states.push(state),
    close: () => { closed++; },
  });
  const send = (msg) => app.postMessage(Object.assign({ session }, msg));
  return { page, app, received, listeners, states, send,
    get closed() { return closed; }, get opened() { return opened; }, get destroyed() { return destroyed; },
    get options() { return createOptions; } };
}

const config = { type: "config", linkToken: "link-sandbox-123" };

test("the page announces itself on its session's channel and opens Plaid Link with the token", () => {
  const f = fixture();
  assert.deepEqual(f.received, [{ session, type: "ready" }]);
  f.send(config);
  assert.equal(f.options.token, "link-sandbox-123");
  assert.equal(f.opened, 1);
  assert.equal(f.states.at(-1), "loading");
  f.options.onLoad();
  assert.equal(f.states.at(-1), "ready");
  // A second config (another reply) does not create Link twice.
  f.send(config);
  assert.equal(f.opened, 1);
});

test("another session's channel never hears the page", () => {
  const f = fixture();
  let heard = 0;
  const other = new f.app.constructor(bank.channelPrefix + "someone-elses-attempt");
  other.onmessage = () => { heard++; };
  f.send(config);
  f.options.onSuccess("public-sandbox-1", { institution: { name: "Chase", institution_id: "ins_3" } });
  assert.equal(heard, 0);
});

test("success posts the public token, the institution and the accounts, then closes", () => {
  const f = fixture();
  f.send(config);
  f.options.onSuccess("public-sandbox-1", {
    institution: { name: "Chase", institution_id: "ins_3" },
    accounts: [{ id: "acc_1", name: "Plaid Checking", mask: "0000", type: "depository", subtype: "checking", verification_status: null }],
    link_session_id: "ls_1",
  });
  assert.deepEqual(f.received.at(-1), {
    session, type: "success", publicToken: "public-sandbox-1", institution: "Chase", institutionId: "ins_3",
    accounts: [{ id: "acc_1", name: "Plaid Checking", mask: "0000", type: "depository", subtype: "checking" }],
  });
  assert.equal(f.closed, 1);
  // Closing the window afterwards is not a cancel.
  f.listeners.pagehide();
  assert.equal(f.received.filter((m) => m.type === "cancel").length, 0);
});

test("update mode may bring no public token and still succeeds", () => {
  const f = fixture();
  f.send(config);
  f.options.onSuccess(null, { institution: null });
  assert.deepEqual(f.received.at(-1), { session, type: "success", publicToken: "", institution: "", institutionId: "", accounts: [] });
});

test("exit, an error and closing the window by hand each post one cancel or failure", () => {
  const exit = fixture();
  exit.send(config);
  exit.options.onExit(null, { status: "requires_credentials" });
  assert.deepEqual(exit.received.at(-1), { session, type: "cancel" });
  assert.equal(exit.received.filter((m) => m.type === "cancel").length, 1);

  const failure = fixture();
  failure.send(config);
  failure.options.onExit({ error_type: "ITEM_ERROR", error_code: "INVALID_CREDENTIALS", error_message: "the password typed", display_message: "x" }, {});
  assert.deepEqual(failure.received.at(-1), { session, type: "failure", reason: "plaid", errorCode: "INVALID_CREDENTIALS" });

  const closedByHand = fixture();
  closedByHand.listeners.pagehide();
  assert.deepEqual(closedByHand.received.at(-1), { session, type: "cancel" });

  const cancelButton = fixture();
  cancelButton.send(config);
  cancelButton.page.cancel();
  assert.equal(cancelButton.received.filter((m) => m.type === "cancel").length, 1);
  assert.equal(cancelButton.closed, 1);
});

test("messages for another session are ignored", () => {
  const f = fixture();
  f.app.postMessage({ ...config, session: "someone-elses-attempt" });
  assert.equal(f.options, null);
  f.app.postMessage({ type: "close", session: "someone-elses-attempt" });
  assert.equal(f.closed, 0);
});

test("the app can close the page, which tears Link down", () => {
  const f = fixture();
  f.send(config);
  f.send({ type: "close" });
  assert.equal(f.closed, 1);
  assert.equal(f.destroyed, 1);
  assert.equal(f.states.at(-1), "closed");
});

test("a Plaid script that did not load, a bad token or no token reports a failure", () => {
  const missing = fixture({ plaid: "missing" });
  missing.send(config);
  assert.deepEqual(missing.received.at(-1), { session, type: "failure", reason: "unavailable" });

  const throws = fixture({ plaid: "throws" });
  throws.send(config);
  assert.deepEqual(throws.received.at(-1), { session, type: "failure", reason: "setup" });

  const empty = fixture();
  empty.send({ type: "config" });
  assert.deepEqual(empty.received.at(-1), { session, type: "failure", reason: "config" });
});

test("a page opened without a valid session does nothing", () => {
  for (const hash of ["", "#s=short", "#s=has spaces in it!!", "#x=abcdefghijklmnop1234"]) {
    const f = fixture({ hash });
    assert.equal(f.page, null);
    assert.deepEqual(f.received, []);
    assert.equal(f.states.at(-1), "invalid");
  }
});
