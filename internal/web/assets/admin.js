const FLASH_KEY = "kokekokkor:admin:flash";
const THEME_KEY = "kokekokkor:theme";
const DENSITY_KEY = "kokekokkor:density";

function applyAppearance(theme, density) {
  const root = document.documentElement;
  if (theme) {
    root.dataset.theme = theme;
    root.style.colorScheme = theme === "latte" ? "light" : "dark";
  }
  if (density) {
    root.dataset.density = density;
  }
  document.querySelectorAll("[data-theme-select]").forEach((select) => {
    select.value = root.dataset.theme || "mocha";
  });
  document.querySelectorAll("[data-density-select]").forEach((select) => {
    select.value = root.dataset.density || "comfortable";
  });
}

applyAppearance();

document.addEventListener("change", (event) => {
  const target = event.target;
  if (!target || !target.matches) {
    return;
  }
  if (target.matches("[data-theme-select]")) {
    applyAppearance(target.value, null);
    try {
      localStorage.setItem(THEME_KEY, target.value);
    } catch {
      // localStorage may be unavailable in locked-down browser contexts.
    }
    return;
  }
  if (target.matches("[data-density-select]")) {
    applyAppearance(null, target.value);
    try {
      localStorage.setItem(DENSITY_KEY, target.value);
    } catch {
      // localStorage may be unavailable in locked-down browser contexts.
    }
  }
});

function clearAlerts() {
  const alerts = document.getElementById("admin-alerts");
  if (alerts) {
    alerts.replaceChildren();
  }
}

function buildSuccessBanner(message) {
  const wrap = document.createElement("div");
  wrap.className =
    "rounded-xl border border-[var(--ctp-green)]/30 bg-[var(--ctp-green)]/10 p-3.5 text-xs text-[var(--ctp-green-ink)] shadow-2xl shadow-[var(--ctp-crust)]/60";
  wrap.setAttribute("data-alert-banner", "");
  wrap.setAttribute("data-flash-success", "");

  const row = document.createElement("div");
  row.className = "flex items-start justify-between gap-3";

  const alert = document.createElement("div");
  alert.className = "alert flex-1 leading-relaxed";
  alert.setAttribute("role", "status");
  alert.textContent = message;

  const button = document.createElement("button");
  button.type = "button";
  button.setAttribute("data-dismiss-alert", "");
  button.setAttribute("aria-label", "Dismiss notification");
  button.className =
    "shrink-0 rounded-md px-1.5 py-0.5 text-base leading-none text-[var(--ctp-green-ink)] transition hover:bg-[var(--ctp-green)]/20 hover:text-[var(--ctp-text)]";
  button.textContent = "×";

  row.append(alert, button);
  wrap.append(row);
  return wrap;
}

function scheduleSuccessDismiss() {
  const alerts = document.getElementById("admin-alerts");
  if (!alerts) {
    return;
  }
  const banner = alerts.querySelector("[data-flash-success]");
  if (!banner) {
    return;
  }
  setTimeout(() => {
    if (banner.isConnected) {
      alerts.replaceChildren();
    }
  }, 5000);
}

function consumeFlash() {
  let raw;
  try {
    raw = sessionStorage.getItem(FLASH_KEY);
    if (!raw) {
      return;
    }
    sessionStorage.removeItem(FLASH_KEY);
  } catch {
    return;
  }

  let flash;
  try {
    flash = JSON.parse(raw);
  } catch {
    return;
  }

  const alerts = document.getElementById("admin-alerts");
  if (!alerts) {
    return;
  }
  alerts.replaceChildren(buildSuccessBanner(flash.message || "Changes saved"));
  scheduleSuccessDismiss();
  if (typeof flash.scrollY === "number") {
    requestAnimationFrame(() => window.scrollTo(0, flash.scrollY));
  }
}

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", consumeFlash);
} else {
  consumeFlash();
}

let drawerReturnFocus = null;
let providerDrawerReturnFocus = null;

function updateBodyScrollLock() {
  const mobileDrawer = document.getElementById("mobile-nav");
  const mobileOpen = Boolean(mobileDrawer && !mobileDrawer.classList.contains("hidden"));
  document.body.classList.toggle("overflow-hidden", mobileOpen || isProviderDrawerOpen());
}

function setDrawerOpen(open) {
  const drawer = document.getElementById("mobile-nav");
  if (!drawer) {
    return;
  }
  const trigger = document.querySelector('[data-open-drawer="mobile-nav"]');
  if (open) {
    drawerReturnFocus = document.activeElement;
    drawer.classList.remove("hidden");
    updateBodyScrollLock();
    if (trigger) {
      trigger.setAttribute("aria-expanded", "true");
    }
    const close = drawer.querySelector("[data-drawer-close]");
    if (close && close.focus) {
      close.focus();
    }
  } else {
    drawer.classList.add("hidden");
    updateBodyScrollLock();
    if (trigger) {
      trigger.setAttribute("aria-expanded", "false");
    }
    if (drawerReturnFocus && drawerReturnFocus.focus) {
      drawerReturnFocus.focus();
    }
    drawerReturnFocus = null;
  }
}

function providerDrawerRoot() {
  return document.querySelector("[data-provider-drawer]");
}

function providerDrawerDialog(root) {
  return root ? root.querySelector("[data-provider-drawer-dialog]") : null;
}

function providerDrawerPanels(root) {
  return root ? Array.from(root.querySelectorAll("[data-provider-drawer-panel]")) : [];
}

function isProviderDrawerOpen() {
  const root = providerDrawerRoot();
  return Boolean(root && !root.classList.contains("hidden"));
}

function activeProviderDrawerPanel() {
  const root = providerDrawerRoot();
  if (!root || root.classList.contains("hidden")) {
    return null;
  }
  return providerDrawerPanels(root).find((panel) => !panel.classList.contains("hidden")) || null;
}

function syncProviderDrawerTriggers(panelID, expanded) {
  document.querySelectorAll("[data-toggle-editor]").forEach((button) => {
    const matches = Boolean(panelID) && button.getAttribute("aria-controls") === panelID;
    setExpanded(button, matches && expanded);
  });
  const openAdd = document.querySelector("[data-open-add-provider]");
  if (openAdd) {
    openAdd.setAttribute("aria-expanded", panelID === "add-provider-panel" && expanded ? "true" : "false");
  }
}

function providerDrawerFocusable(panel) {
  if (!panel) {
    return [];
  }
  return Array.from(
    panel.querySelectorAll(
      'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
    ),
  ).filter((element) => element.offsetParent !== null);
}

function openProviderDrawer(panelID, focusSelector) {
  const root = providerDrawerRoot();
  const dialog = providerDrawerDialog(root);
  if (!root || !dialog) {
    return;
  }
  const panels = providerDrawerPanels(root);
  let active = null;
  for (const panel of panels) {
    const show = panel.id === panelID;
    panel.classList.toggle("hidden", !show);
    if (show) {
      active = panel;
    }
  }
  if (!active) {
    return;
  }
  if (!isProviderDrawerOpen()) {
    providerDrawerReturnFocus = document.activeElement;
  }
  root.classList.remove("hidden");
  updateBodyScrollLock();
  const labelledBy = active.getAttribute("aria-labelledby");
  if (labelledBy) {
    dialog.setAttribute("aria-labelledby", labelledBy);
  } else {
    dialog.removeAttribute("aria-labelledby");
  }
  syncProviderDrawerTriggers(panelID, true);
  const focusTarget = focusSelector ? active.querySelector(focusSelector) : null;
  if (focusTarget && focusTarget.focus) {
    focusTarget.focus({ preventScroll: true });
  } else if (dialog.focus) {
    dialog.focus({ preventScroll: true });
  }
}

function closeProviderDrawer(options = {}) {
  const restoreFocus = options.restoreFocus !== false;
  const root = providerDrawerRoot();
  const dialog = providerDrawerDialog(root);
  if (!root) {
    return;
  }
  const active = activeProviderDrawerPanel();
  const activeID = active ? active.id : "";
  root.classList.add("hidden");
  providerDrawerPanels(root).forEach((panel) => panel.classList.add("hidden"));
  if (dialog) {
    dialog.removeAttribute("aria-labelledby");
  }
  if (activeID === "add-provider-panel") {
    syncProviderDrawerTriggers("add-provider-panel", false);
  } else if (activeID) {
    syncProviderDrawerTriggers(activeID, false);
  } else {
    syncProviderDrawerTriggers(null, false);
  }
  updateBodyScrollLock();
  if (restoreFocus && providerDrawerReturnFocus && providerDrawerReturnFocus.isConnected && providerDrawerReturnFocus.focus) {
    providerDrawerReturnFocus.focus();
  }
  providerDrawerReturnFocus = null;
}

const providerFilter = { query: "", protocol: "all", status: "all" };
let providerFilterCache = null;
let routeFilterCache = null;
let providerFilterFrame = 0;
let routeFilterFrame = 0;

function setHidden(element, hidden) {
  if (element && element.classList.contains("hidden") !== hidden) {
    element.classList.toggle("hidden", hidden);
  }
}

function setExpanded(button, expanded) {
  if (!button) {
    return;
  }
  const value = expanded ? "true" : "false";
  if (button.getAttribute("aria-expanded") !== value) {
    button.setAttribute("aria-expanded", value);
  }
}

function getProviderFilterCache() {
  if (providerFilterCache) {
    return providerFilterCache;
  }
  const rows = document.querySelectorAll("[data-provider-row]");
  if (rows.length === 0) {
    return null;
  }
  const entries = Array.from(rows, (row) => {
    const id = row.dataset.providerRow || "";
    const protocol = row.dataset.protocol || "";
    const baseUrl = row.dataset.baseUrl || "";
    return {
      row,
      protocol,
      status: row.dataset.status || "",
      haystack: `${id} ${protocol} ${baseUrl}`.toLowerCase(),
      editor: document.getElementById(`provider-editor-${id}`),
      toggle: row.querySelector("[data-toggle-editor]"),
    };
  });
  providerFilterCache = {
    entries,
    counter: document.querySelector('[data-filter-count="providers"]'),
  };
  return providerFilterCache;
}

function filterProviders() {
  const cache = getProviderFilterCache();
  if (!cache) {
    return;
  }
  const query = providerFilter.query.trim().toLowerCase();
  let visible = 0;
  for (const entry of cache.entries) {
    const match =
      (!query || entry.haystack.includes(query)) &&
      (providerFilter.protocol === "all" || entry.protocol === providerFilter.protocol) &&
      (providerFilter.status === "all" || entry.status === providerFilter.status);
    setHidden(entry.row, !match);
    if (match) {
      visible++;
    } else {
      if (isProviderDrawerOpen() && entry.editor && !entry.editor.classList.contains("hidden")) {
        closeProviderDrawer({ restoreFocus: false });
      }
      setExpanded(entry.toggle, false);
    }
  }
  if (cache.counter) {
    const total = cache.entries.length;
    const text = visible === total ? `${total} providers` : `${visible} of ${total} providers`;
    if (cache.counter.textContent !== text) {
      cache.counter.textContent = text;
    }
  }
}

function scheduleProviderFilter() {
  if (providerFilterFrame) {
    return;
  }
  providerFilterFrame = requestAnimationFrame(() => {
    providerFilterFrame = 0;
    filterProviders();
  });
}

document.addEventListener("click", (event) => {
  const openAdd = event.target.closest("[data-open-add-provider]");
  if (openAdd) {
    event.preventDefault();
    openProviderDrawer("add-provider-panel", 'input[name="provider_id"]');
    return;
  }

  const closeProvider = event.target.closest("[data-close-provider-drawer]");
  if (closeProvider) {
    closeProviderDrawer();
    return;
  }

  const editToggle = event.target.closest("[data-toggle-editor]");
  if (editToggle) {
    const id = editToggle.getAttribute("data-toggle-editor");
    const panel = document.getElementById(`provider-editor-${id}`);
    if (panel) {
      if (isProviderDrawerOpen() && !panel.classList.contains("hidden")) {
        closeProviderDrawer();
      } else {
        openProviderDrawer(panel.id);
      }
    }
    return;
  }

  const protocolFilter = event.target.closest("[data-filter-protocol]");
  if (protocolFilter) {
    providerFilter.protocol = protocolFilter.getAttribute("data-filter-protocol") || "all";
    document.querySelectorAll("[data-filter-protocol]").forEach((button) => {
      const active = button === protocolFilter;
      button.setAttribute("aria-pressed", active ? "true" : "false");
      button.classList.toggle("bg-[var(--ctp-blue)]/15", active);
      button.classList.toggle("text-[var(--ctp-blue-ink)]", active);
      button.classList.toggle("text-[var(--ctp-body)]", !active);
    });
    filterProviders();
    return;
  }

  const openDrawer = event.target.closest("[data-open-drawer]");
  if (openDrawer) {
    setDrawerOpen(true);
    return;
  }

  const closeDrawer = event.target.closest("[data-drawer-close]");
  if (closeDrawer) {
    setDrawerOpen(false);
    return;
  }

  const dismiss = event.target.closest("[data-dismiss-alert]");
  if (dismiss) {
    clearAlerts();
    return;
  }

  const toggle = event.target.closest("[data-toggle-password]");
  if (toggle) {
    const input = document.getElementById(toggle.getAttribute("data-toggle-password"));
    if (input) {
      const show = input.type === "password";
      input.type = show ? "text" : "password";
      toggle.textContent = show ? "Hide" : "Show";
      toggle.setAttribute("aria-pressed", show ? "true" : "false");
    }
    return;
  }

  const copy = event.target.closest("[data-copy]");
  if (copy) {
    const value = copy.getAttribute("data-copy") || "";
    const original = copy.textContent;
    const originalLabel = copy.getAttribute("aria-label") || "";
    const done = (label) => {
      copy.textContent = label;
      copy.setAttribute("aria-label", label);
      setTimeout(() => {
        if (copy.isConnected) {
          copy.textContent = original;
          copy.setAttribute("aria-label", originalLabel);
        }
      }, 1400);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(value).then(
        () => done("Copied"),
        () => done("Copy failed"),
      );
    } else {
      done("Copy failed");
    }
    return;
  }

  const navLink = event.target.closest("header details a");
  if (navLink) {
    const details = navLink.closest("details");
    if (details) {
      details.removeAttribute("open");
    }
    return;
  }

  document.querySelectorAll("header details[open]").forEach((details) => {
    if (!details.contains(event.target)) {
      details.removeAttribute("open");
    }
  });
});

function getRouteFilterCache() {
  if (routeFilterCache) {
    return routeFilterCache;
  }
  const rows = document.querySelectorAll("[data-route-row]");
  if (rows.length === 0) {
    return null;
  }
  routeFilterCache = {
    entries: Array.from(rows, (row) => ({
      row,
      haystack: (row.textContent || "").toLowerCase(),
    })),
    counter: document.querySelector('[data-filter-count="routes"]'),
  };
  return routeFilterCache;
}

function filterRoutes(query) {
  const cache = getRouteFilterCache();
  if (!cache) {
    return;
  }
  const needle = query.trim().toLowerCase();
  let visible = 0;
  for (const entry of cache.entries) {
    const match = !needle || entry.haystack.includes(needle);
    setHidden(entry.row, !match);
    if (match) {
      visible++;
    }
  }
  if (cache.counter) {
    const total = cache.entries.length;
    const text = visible === total ? `${total} routes` : `${visible} of ${total} routes`;
    if (cache.counter.textContent !== text) {
      cache.counter.textContent = text;
    }
  }
}

let pendingRouteQuery = "";

function scheduleRouteFilter(query) {
  pendingRouteQuery = query;
  if (routeFilterFrame) {
    return;
  }
  routeFilterFrame = requestAnimationFrame(() => {
    routeFilterFrame = 0;
    filterRoutes(pendingRouteQuery);
  });
}

document.addEventListener("input", (event) => {
  const target = event.target;
  if (target && target.matches && target.matches('[data-filter-search="providers"]')) {
    providerFilter.query = target.value;
    scheduleProviderFilter();
  }
  if (target && target.matches && target.matches('[data-filter-search="routes"]')) {
    scheduleRouteFilter(target.value);
  }
});

document.addEventListener("change", (event) => {
  const target = event.target;
  if (target && target.matches && target.matches("[data-filter-status]")) {
    providerFilter.status = target.value;
    filterProviders();
  }
});

document.addEventListener("keydown", (event) => {
  if (event.key === "Escape") {
    if (isProviderDrawerOpen()) {
      closeProviderDrawer();
      return;
    }
    clearAlerts();
    setDrawerOpen(false);
    document.querySelectorAll("header details[open]").forEach((details) => {
      details.removeAttribute("open");
    });
    return;
  }
  if (event.key !== "Tab" || !isProviderDrawerOpen()) {
    return;
  }
  const root = providerDrawerRoot();
  const dialog = providerDrawerDialog(root);
  const active = activeProviderDrawerPanel();
  const focusable = providerDrawerFocusable(active);
  if (focusable.length === 0) {
    event.preventDefault();
    if (dialog && dialog.focus) {
      dialog.focus({ preventScroll: true });
    }
    return;
  }
  const first = focusable[0];
  const last = focusable[focusable.length - 1];
  const activeElement = document.activeElement;
  const inPanel = active && activeElement && active.contains(activeElement);
  if (!inPanel && activeElement !== dialog) {
    event.preventDefault();
    (event.shiftKey ? last : first).focus();
    return;
  }
  if (event.shiftKey && (activeElement === first || activeElement === dialog)) {
    event.preventDefault();
    last.focus();
  } else if (!event.shiftKey && activeElement === last) {
    event.preventDefault();
    first.focus();
  }
});

document.addEventListener("htmx:before:request", (event) => {
  const ctx = event.detail && event.detail.ctx;
  const source = ctx && ctx.sourceElement;
  const form = source && source.closest ? source.closest("form") : null;
  if (form) {
    form.querySelectorAll('button[type="submit"]').forEach((button) => {
      button.disabled = true;
      button.classList.add("opacity-60", "cursor-wait");
    });
  }
});

document.addEventListener("htmx:finally:request", (event) => {
  const ctx = event.detail && event.detail.ctx;
  const source = ctx && ctx.sourceElement;
  const form = source && source.closest ? source.closest("form") : null;
  if (form) {
    form.querySelectorAll('button[type="submit"]').forEach((button) => {
      button.disabled = false;
      button.classList.remove("opacity-60", "cursor-wait");
    });
  }
});

document.addEventListener("htmx:after:request", (event) => {
  const ctx = event.detail && event.detail.ctx;
  if (!ctx || !ctx.response || !ctx.hx) {
    return;
  }
  if (ctx.response.status === 204 && ctx.hx.refresh === "true") {
    try {
      sessionStorage.setItem(
        FLASH_KEY,
        JSON.stringify({ message: "Changes saved", scrollY: window.scrollY }),
      );
    } catch {
      // sessionStorage can be unavailable in locked-down browser contexts.
    }
  }
});

document.addEventListener("htmx:after:swap", (event) => {
  providerFilterCache = null;
  routeFilterCache = null;
  const ctx = event.detail && event.detail.ctx;
  if (ctx && ctx.target === document.body) {
    clearAlerts();
    providerDrawerReturnFocus = null;
    updateBodyScrollLock();
  }
});

const logsLive = {
  root: null,
  timer: 0,
  filterTimer: 0,
  enabled: true,
  requestSeq: 0,
  lastHTML: "",
};

function logsLiveRoot() {
  return document.querySelector("[data-logs-page]");
}

function stopLogsTimer() {
  if (logsLive.timer) {
    clearInterval(logsLive.timer);
    logsLive.timer = 0;
  }
}

function setLogsLiveIndicator(root, state) {
  const label = root && root.querySelector("[data-logs-live-label]");
  const autoLabel = root && root.querySelector("[data-logs-autorefresh-label]");
  if (label) {
    if (state === "paused") {
      label.textContent = "Paused";
    } else if (state === "offline") {
      label.textContent = "Reconnecting…";
    } else {
      label.textContent = "Live";
    }
  }
  if (autoLabel) {
    autoLabel.textContent = logsLive.enabled ? "Auto-refresh · 2s" : "Auto-refresh paused";
  }
}

function logsFilterURL(root) {
  const form = root.querySelector("[data-logs-filters]");
  const params = new URLSearchParams();
  if (form) {
    new FormData(form).forEach((value, key) => {
      const text = String(value).trim();
      if (text && text !== "all") {
        params.set(key, text);
      }
    });
  }
  const query = params.toString();
  const base = root.dataset.logsLiveUrl || "/admin/logs/live";
  return query ? `${base}?${query}` : base;
}

async function refreshLogsLive(manual = false) {
  const root = logsLiveRoot();
  if (!root || (!logsLive.enabled && !manual) || (!manual && document.hidden)) {
    return;
  }
  const target = root.querySelector("[data-logs-live]");
  if (!target) {
    return;
  }
  const seq = ++logsLive.requestSeq;
  try {
    const response = await fetch(logsFilterURL(root), {
      headers: { Accept: "text/html" },
      credentials: "same-origin",
    });
    if (!response.ok || (response.redirected && response.url.includes("/admin/login"))) {
      throw new Error(`logs refresh HTTP ${response.status}`);
    }
    const html = await response.text();
    if (seq !== logsLive.requestSeq) {
      return;
    }
    if (!html.includes("data-logs-live-content")) {
      throw new Error("logs refresh returned an unexpected fragment");
    }
    if (logsLive.lastHTML !== html) {
      const scroll = target.querySelector("[data-logs-scroll]");
      const scrollTop = scroll ? scroll.scrollTop : 0;
      logsLive.lastHTML = html;
      target.innerHTML = html;
      const nextScroll = target.querySelector("[data-logs-scroll]");
      if (nextScroll) {
        nextScroll.scrollTop = scrollTop;
      }
    }
    setLogsLiveIndicator(root, logsLive.enabled ? "live" : "paused");
  } catch {
    if (root.isConnected && logsLive.enabled) {
      setLogsLiveIndicator(root, "offline");
    }
  }
}

function startLogsTimer(root) {
  stopLogsTimer();
  const interval = Math.max(1000, Number(root.dataset.logsRefreshMs) || 2000);
  logsLive.timer = setInterval(() => refreshLogsLive(), interval);
}

function syncLogsAutoRefresh(root) {
  const button = root.querySelector("[data-logs-autorefresh]");
  if (button) {
    button.setAttribute("aria-pressed", logsLive.enabled ? "true" : "false");
  }
  if (logsLive.enabled) {
    startLogsTimer(root);
    setLogsLiveIndicator(root, "live");
  } else {
    stopLogsTimer();
    setLogsLiveIndicator(root, "paused");
  }
}

function initLogsLive() {
  const root = logsLiveRoot();
  if (!root) {
    stopLogsTimer();
    logsLive.root = null;
    return;
  }
  if (logsLive.root === root) {
    return;
  }
  stopLogsTimer();
  logsLive.root = root;
  logsLive.enabled = true;
  logsLive.lastHTML = "";
  syncLogsAutoRefresh(root);
}

document.addEventListener("click", (event) => {
  const toggle = event.target.closest && event.target.closest("[data-logs-autorefresh]");
  if (!toggle) {
    return;
  }
  const root = logsLiveRoot();
  if (!root) {
    return;
  }
  event.preventDefault();
  logsLive.enabled = !logsLive.enabled;
  syncLogsAutoRefresh(root);
  if (logsLive.enabled) {
    refreshLogsLive();
  }
});

document.addEventListener("input", (event) => {
  const target = event.target;
  if (!target || !target.matches || !target.matches('[data-logs-filter="query"]')) {
    return;
  }
  if (logsLive.filterTimer) {
    clearTimeout(logsLive.filterTimer);
  }
  logsLive.filterTimer = setTimeout(() => {
    logsLive.filterTimer = 0;
    refreshLogsLive(true);
  }, 250);
});

document.addEventListener("change", (event) => {
  const target = event.target;
  if (!target || !target.matches || !target.matches('[data-logs-filter="provider"], [data-logs-filter="status"]')) {
    return;
  }
  refreshLogsLive(true);
});

document.addEventListener("submit", (event) => {
  const form = event.target;
  if (!form || !form.matches || !form.matches("[data-logs-filters]")) {
    return;
  }
  event.preventDefault();
  refreshLogsLive(true);
});

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", initLogsLive);
} else {
  initLogsLive();
}
document.addEventListener("htmx:after:swap", initLogsLive);
document.addEventListener("htmx:after:settle", initLogsLive);
document.addEventListener("htmx:after:history:restore", initLogsLive);
document.addEventListener("visibilitychange", () => {
  if (!document.hidden && logsLive.enabled) {
    refreshLogsLive();
  }
});
