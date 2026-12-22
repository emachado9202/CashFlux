// The service worker's half of push notifications (web/sw.js "push" and
// "notificationclick"), run in a bare VM the way sw-cache.test.mjs does.
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/sw.js", import.meta.url), "utf8");
const origin = "https://cashflux.test";

function worker(windows = []) {
  const listeners = new Map();
  const shown = [];
  const opened = [];
  const self = {
    location: { href: `${origin}/sw.js?build=test`, origin },
    registration: {
      scope: `${origin}/`,
      showNotification: async (title, options) => { shown.push({ title, options }); },
    },
    clients: {
      claim: async () => {},
      matchAll: async () => windows,
      openWindow: async (url) => { opened.push(url); },
    },
    addEventListener: (name, listener) => listeners.set(name, listener),
  };
  const context = vm.createContext({ self, caches: {}, URL, Request, Response, fetch: async () => new Response(""), console });
  vm.runInContext(source, context);
  return { listeners, shown, opened };
}

// dispatch runs a listener and waits for what it handed to waitUntil.
async function dispatch(listener, event) {
  const pending = [];
  listener({ ...event, waitUntil: (p) => pending.push(p) });
  await Promise.all(pending);
}

test("a push shows the bank and the count the server sent", async () => {
  const { listeners, shown } = worker();
  const notice = { title: "Chase", body: "3 new transactions", url: "/transactions" };
  await dispatch(listeners.get("push"), { data: { json: () => notice } });
  assert.equal(shown.length, 1);
  assert.equal(shown[0].title, "Chase");
  assert.equal(shown[0].options.body, "3 new transactions");
  assert.equal(shown[0].options.data.url, "/transactions");
  assert.equal("tag" in shown[0].options, false);
});

test("a tagged push replaces its earlier notice", async () => {
  const { listeners, shown } = worker();
  await dispatch(listeners.get("push"), { data: { json: () => ({ title: "Chase", body: "Sign in again", url: "/accounts", tag: "bank-signin-chase" }) } });
  assert.equal(shown[0].options.tag, "bank-signin-chase");
});

// Safari ends a subscription whose push shows nothing.
test("a push that cannot be read still shows a notification", async () => {
  for (const data of [null, { json: () => { throw new Error("not json"); } }, { json: () => ({ title: 7, body: {} }) }, { json: () => null }]) {
    const { listeners, shown } = worker();
    await dispatch(listeners.get("push"), { data });
    assert.equal(shown.length, 1);
    assert.equal(shown[0].title, "CashFlux");
    assert.equal(typeof shown[0].options.body, "string");
    assert.notEqual(shown[0].options.body, "");
  }
});

test("a tap brings the open app forward and leaves its page alone", async () => {
  let focused = 0, navigated = 0;
  const { listeners, opened } = worker([{ focus: async () => { focused++; }, navigate: async () => { navigated++; } }]);
  let closed = false;
  await dispatch(listeners.get("notificationclick"), { notification: { close: () => { closed = true; }, data: { url: "/transactions" } } });
  assert.equal(closed, true);
  assert.equal(focused, 1);
  assert.equal(navigated, 0);
  assert.deepEqual(opened, []);
});

test("a tap with no window open opens only a page of the app", async () => {
  const cases = [
    ["/transactions", `${origin}/transactions`],
    ["/accounts", `${origin}/accounts`],
    ["", `${origin}/`],
    ["https://evil.example/x", `${origin}/`],
    ["//evil.example/x", `${origin}/`],
    ["javascript:alert(1)", `${origin}/`],
  ];
  for (const [url, want] of cases) {
    const { listeners, opened } = worker([]);
    await dispatch(listeners.get("notificationclick"), { notification: { close: () => {}, data: { url } } });
    assert.deepEqual(opened, [want], `tap on a notice for ${JSON.stringify(url)}`);
  }
  const { listeners, opened } = worker([]);
  await dispatch(listeners.get("notificationclick"), { notification: { close: () => {}, data: null } });
  assert.deepEqual(opened, [`${origin}/`]);
});
