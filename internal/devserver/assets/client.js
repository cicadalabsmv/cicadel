(() => {
  const host = document.createElement("cicadel-dev");
  const shadow = host.attachShadow({ mode: "open" });
  const sheet = document.createElement("link");
  sheet.rel = "stylesheet";
  sheet.href = "/_cicadel/dev/client.css";
  const panel = document.createElement("section");
  panel.setAttribute("role", "status");
  panel.hidden = true;
  shadow.append(sheet, panel);
  if (document.body) document.body.append(host);
  else document.addEventListener("DOMContentLoaded", () => document.body.append(host), { once: true });

  const base = "/_cicadel/dev/";
  const client = crypto.randomUUID();
  const send = window.fetch.bind(window);
  const times = [];
  const badge = document.createElement("details");
  badge.className = "runtime";
  badge.hidden = true;
  const summary = document.createElement("summary");
  const description = document.createElement("pre");
  badge.append(summary, description);
  shadow.append(badge);

  function pathname(value) {
    try {
      return new URL(value || location.href, location.href).pathname;
    } catch {
      return "";
    }
  }

  function showFailure(status, path) {
    if (status < 500 || path.startsWith(base)) return;
    summary.textContent = "Server error · " + status;
    description.textContent = "Run cicadel dev errors --kind runtime for details.";
    badge.hidden = false;
  }
  const status = Number(document.currentScript?.dataset.status);
  if (status) showFailure(status, pathname());

  function report(type, message, url, status, stack) {
    try {
      const path = pathname(url);
      if (path.startsWith(base)) return;
      const now = performance.now();
      while (times.length && now - times[0] >= 1000) times.shift();
      if (times.length >= 50) return;
      const body = JSON.stringify({ client, type, message, url: path, status, stack });
      if (new TextEncoder().encode(body).length > 16384) return;
      times.push(now);
      send(base + "telemetry", {
        method: "POST", headers: { "Content-Type": "application/json" },
        credentials: "omit", redirect: "error", referrerPolicy: "no-referrer", body,
      }).catch(() => {});
    } catch {
      // Instrumentation must never change the application's error handling.
    }
  }

  window.addEventListener("error", event => {
    const target = event.target;
    if (["IMG", "SCRIPT", "LINK"].includes(target?.tagName)) {
      report("resource", target.tagName, target.currentSrc || target.src || target.href);
    } else if (event.message) {
      report("error", event.message, event.filename, undefined, event.error?.stack);
    }
  }, true);
  window.addEventListener("unhandledrejection", event => {
    report("unhandledrejection", String(event.reason), undefined, undefined, event.reason?.stack);
  });
  for (const level of ["error", "warn"]) {
    const original = console[level];
    console[level] = function (...args) {
      original.apply(this, args);
      try {
        const message = args.map(arg => {
          if (arg instanceof Error) return arg.message;
          return typeof arg === "object" ? "[object]" : String(arg);
        }).join(" ");
        report("console." + level, message);
      } catch {
        // Keep the original console call even for objects that throw on inspection.
      }
    };
  }

  window.fetch = async function (input, ...args) {
    const url = input?.url || input;
    try {
      const response = await send(input, ...args);
      if (response.status >= 400) report("fetch", response.statusText, response.url || url, response.status);
      return response;
    } catch (error) {
      report("fetch", String(error), url);
      throw error;
    }
  };

  const open = XMLHttpRequest.prototype.open;
  const urls = new WeakMap();
  XMLHttpRequest.prototype.open = function (method, url, ...args) {
    if (!urls.has(this)) {
      this.addEventListener("loadend", () => {
        const path = pathname(this.responseURL || urls.get(this));
        if (this.status >= 400 || this.status === 0) report("xhr", this.statusText, path, this.status);
      });
    }
    urls.set(this, url);
    return open.call(this, method, url, ...args);
  };
  // HTMX 4 reports fetch responses via detail.ctx. Older clients use xhr.
  for (const type of ["response:error", "error", "responseError", "sendError", "swapError", "targetError", "timeout"]) {
    document.addEventListener("htmx:" + type, event => {
      const detail = event.detail || {};
      const xhr = detail.xhr;
      const response = detail.ctx?.response;
      const path = pathname(response?.raw?.url || xhr?.responseURL || urls.get(xhr) || detail.requestConfig?.path);
      const status = response?.status ?? xhr?.status;
      if (status >= 500) showFailure(status, path);
      report(event.type, String(detail.error || type), path, status);
    });
  }

  const fallback = document.getElementById("cicadel-failure");
  let failed = Boolean(fallback);
  let revision;
  let timer;
  const source = new EventSource("/_cicadel/dev/events");
  function reload() {
    source.close();
    location.reload();
  }

  const replacements = new Map();
  function swapCSS() {
    // A second save may win the race with an earlier stylesheet download.
    for (const pending of replacements.values()) pending.remove();
    replacements.clear();
    for (const old of document.querySelectorAll('link[rel~="stylesheet"]')) {
      if (old.disabled || !old.href) continue;
      const url = new URL(old.href);
      if (url.origin !== location.origin) continue;
      const next = old.cloneNode();
      url.searchParams.set("_cicadel", String(Date.now()));
      next.href = url.href;
      replacements.set(old, next);
      next.onload = () => {
        if (replacements.get(old) !== next) return;
        replacements.delete(old);
        old.remove();
      };
      next.onerror = () => {
        if (replacements.get(old) === next) replacements.delete(old);
        next.remove();
      };
      old.after(next);
    }
  }

  function update(event) {
    const data = JSON.parse(event.data);
    const missed = event.type === "connected" && revision !== undefined && revision !== data.revision;
    revision = data.revision;
    clearTimeout(timer);
    if (fallback) fallback.hidden = true;
    panel.hidden = false;
    if (data.error) {
      failed = true;
      const error = data.error;
      panel.className = "error";
      const title = document.createElement("h1");
      title.textContent = data.state === "build_error" ? "Build failed" : "Startup failed";
      const details = document.createElement("pre");
      const location = error.file ? [error.file, error.line, error.column].join(":") : "";
      details.textContent = [location, error.message, error.excerpt].filter(Boolean).join("\n\n");
      panel.replaceChildren(title, details);
      return;
    }
    if (data.state === "ready" && (failed || missed || event.type === "reload")) {
      reload();
      return;
    }
    if (event.type === "css-update") swapCSS();
    panel.className = "pill";
    panel.textContent = data.state === "ready" ? "Ready" : "Rebuilding…";
    if (data.state === "ready") timer = setTimeout(() => { panel.hidden = true; }, 900);
  }
  for (const name of ["connected", "rebuilding", "css-update", "reload", "build-error", "startup-error", "ready"]) {
    source.addEventListener(name, update);
  }
})();
