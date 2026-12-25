// Exercise the embedded script with event targets and a recording transport.
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");
const events = [];
const listeners = {};
const elements = {};
function element(tag) {
  return elements[tag] = {
    append() {}, attachShadow() { return element("shadow"); },
    setAttribute() {}, addEventListener(name, fn) { listeners[name] = fn; },
  };
}
const window = element("window");
window.fetch = async (url, options) => {
  if (url === "/_cicadel/dev/telemetry") {
    events.push(JSON.parse(options.body));
    throw new Error("simulate lost telemetry");
  }
  return { url, status: 500, statusText: "Failed" };
};
const document = Object.assign(element("document"), {
  createElement: element, body: element("body"), getElementById() {},
  currentScript: { dataset: { status: "500" } },
});
class XMLHttpRequest {
  open() {}
  addEventListener(name, fn) { this[name] = fn; }
}
const context = {
  window, document, URL, TextEncoder, XMLHttpRequest, performance: { now: () => 0 },
  console: { error() {}, warn() {} }, EventSource: class { addEventListener() {} },
  crypto: { randomUUID: () => "tab" }, location: new URL("http://localhost/home"),
};
vm.runInNewContext(fs.readFileSync("assets/client.js", "utf8"), context);
(async () => {
  assert.equal(elements.details.hidden, false);
  elements.details.hidden = true;
  listeners.error({ message: "exception", filename: "/site.js" });
  listeners.unhandledrejection({ reason: "rejected" });
  context.console.error("failed");
  context.console.warn("warning");
  await window.fetch("/missing?token=canary");
  const xhr = new XMLHttpRequest();
  xhr.open("GET", "/bad");
  xhr.status = 500;
  xhr.loadend();
  for (const tagName of ["IMG", "SCRIPT", "LINK"]) {
    listeners.error({ target: { tagName, src: "/missing" } });
  }
  for (const name of ["responseError", "sendError", "swapError", "targetError", "timeout"]) {
    const type = "htmx:" + name;
    listeners[type]({ type, detail: { xhr } });
  }
  assert.equal(elements.details.hidden, false);
  elements.details.hidden = true;
  listeners["htmx:response:error"]({
    type: "htmx:response:error", detail: { ctx: { response: { status: 503, raw: { url: "/partial" } } } },
  });
  assert.equal(elements.details.hidden, false);
  assert.deepEqual(events.map(e => e.type), [
    "error", "unhandledrejection", "console.error", "console.warn", "fetch", "xhr",
    "resource", "resource", "resource", "htmx:responseError", "htmx:sendError",
    "htmx:swapError", "htmx:targetError", "htmx:timeout", "htmx:response:error",
  ]);
  assert.equal(events[4].status, 500);
  assert.equal(events[4].url, "/missing");
  await window.fetch("/_cicadel/dev/status");
  listeners.error({ target: { tagName: "LINK", href: "/_cicadel/dev/client.css" } });
  context.console.error("é".repeat(9000));
  assert.equal(events.length, 15);
  for (let i = 0; i < 100; i++) context.console.warn("burst");
  assert.equal(events.length, 50);
})().catch(error => { console.error(error); process.exitCode = 1; });
