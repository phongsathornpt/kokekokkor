const FLASH_KEY = "kokekokkor:admin:flash";
const THEME_KEY = "kokekokkor:theme";
const DENSITY_KEY = "kokekokkor:density";
const THEME_COLORS = {
  mocha: "#11111b",
  macchiato: "#181926",
  frappe: "#232634",
  latte: "#dce0e8",
};

function normalizeTheme(theme) {
  return Object.prototype.hasOwnProperty.call(THEME_COLORS, theme) ? theme : "mocha";
}

function applyAppearance(theme, density) {
  const root = document.documentElement;
  if (theme) {
    const resolved = normalizeTheme(theme);
    root.dataset.theme = resolved;
    root.style.colorScheme = resolved === "latte" ? "light" : "dark";
    root.classList.toggle("dark", resolved !== "latte");
    const meta = document.querySelector('meta[name="theme-color"]');
    if (meta) {
      meta.setAttribute("content", THEME_COLORS[resolved]);
    }
  } else {
    const active = normalizeTheme(root.dataset.theme || "mocha");
    root.dataset.theme = active;
    root.style.colorScheme = active === "latte" ? "light" : "dark";
    root.classList.toggle("dark", active !== "latte");
    const meta = document.querySelector('meta[name="theme-color"]');
    if (meta) {
      meta.setAttribute("content", THEME_COLORS[active]);
    }
  }
  if (density) {
    root.dataset.density = density;
  }
  document.querySelectorAll("[data-theme-select]").forEach((select) => {
    select.value = normalizeTheme(root.dataset.theme || "mocha");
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
    "rounded-xl border border-[var(--ctp-green)]/35 border-l-[3px] border-l-[var(--ctp-green-ink)] bg-[color-mix(in_srgb,var(--ctp-green)_10%,var(--ctp-base)_95%)] p-3.5 text-xs text-[var(--ctp-green-ink)] shadow-2xl shadow-[var(--ctp-shadow-color)] backdrop-blur-md";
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
    "inline-flex min-h-[44px] min-w-[44px] shrink-0 cursor-pointer items-center justify-center rounded-md px-1.5 py-0.5 text-base leading-none text-[var(--ctp-green-ink)] transition hover:bg-[var(--ctp-green)]/20 hover:text-[var(--ctp-text)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--ctp-green)]/60 lg:min-h-0 lg:min-w-0";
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
  document.body.classList.toggle("overflow-hidden", mobileOpen || isProviderDrawerOpen() || isLogDetailDrawerOpen());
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
    if (isLogDetailDrawerOpen()) {
      closeLogDetailDrawer();
      return;
    }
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
  if (event.key === "Tab" && isLogDetailDrawerOpen()) {
    trapLogDetailTab(event);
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

let logDetailReturnFocus = null;
let logDetailController = null;
let logDetailRequestSeq = 0;

function logDetailRoot() {
  return document.querySelector("[data-log-detail-drawer]");
}

function logDetailDialog() {
  const root = logDetailRoot();
  return root ? root.querySelector("[data-log-detail-dialog]") : null;
}

function isLogDetailDrawerOpen() {
  const root = logDetailRoot();
  return Boolean(root && !root.classList.contains("hidden"));
}

function logDetailFocusable() {
  const dialog = logDetailDialog();
  if (!dialog) {
    return [];
  }
  return Array.from(
    dialog.querySelectorAll(
      'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
    ),
  ).filter((element) => element.offsetParent !== null);
}

function setLogDetailMessage(body, titleText, message, retryID) {
  if (!body) {
    return;
  }
  body.replaceChildren();
  const box = document.createElement("div");
  box.className = "rounded-xl border border-[var(--ctp-red)]/30 bg-[var(--ctp-red)]/10 p-4";
  const title = document.createElement("p");
  title.className = "text-xs font-semibold text-[var(--ctp-red-ink)]";
  title.textContent = titleText;
  const text = document.createElement("p");
  text.className = "mt-1.5 text-xs leading-relaxed text-[var(--ctp-body)]";
  text.textContent = message;
  box.append(title, text);
  if (retryID) {
    const button = document.createElement("button");
    button.type = "button";
    button.setAttribute("data-log-detail-retry", retryID);
    button.className =
      "mt-3 inline-flex min-h-[44px] items-center justify-center rounded-[10px] border border-[var(--ctp-surface0)] bg-[var(--ctp-mantle)] px-3 py-2 text-xs font-semibold text-[var(--ctp-subtext1)] transition-colors hover:border-[var(--ctp-surface1)] hover:bg-[var(--ctp-surface0)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--ctp-blue)]/55 motion-reduce:transition-none";
    button.textContent = "Retry";
    box.append(button);
  }
  body.append(box);
}

function setLogDetailLoading(body) {
  if (!body) {
    return;
  }
  body.replaceChildren();
  const text = document.createElement("p");
  text.className = "text-xs text-[var(--ctp-muted)]";
  text.textContent = "Loading request details…";
  body.append(text);
}

async function loadLogDetail(id) {
  const root = logDetailRoot();
  const body = root ? root.querySelector("[data-log-detail-body]") : null;
  if (!root || !body || !id) {
    return;
  }
  if (logDetailController) {
    logDetailController.abort();
  }
  const seq = ++logDetailRequestSeq;
  const controller = new AbortController();
  logDetailController = controller;
  const timeout = setTimeout(() => controller.abort(), 10000);
  try {
    const response = await fetch(`/admin/logs/detail?id=${encodeURIComponent(id)}`, {
      headers: { Accept: "text/html" },
      credentials: "same-origin",
      signal: controller.signal,
    });
    if (seq !== logDetailRequestSeq || !isLogDetailDrawerOpen()) {
      return;
    }
    if (response.status === 404) {
      setLogDetailMessage(
        body,
        "Request no longer retained",
        "This request may have rolled out of the 500-entry live buffer or the server restarted.",
        null,
      );
      return;
    }
    if (!response.ok || (response.redirected && response.url.includes("/admin/login"))) {
      throw new Error(`request detail HTTP ${response.status}`);
    }
    const html = await response.text();
    if (seq !== logDetailRequestSeq || !isLogDetailDrawerOpen()) {
      return;
    }
    if (!html.includes("data-log-detail-content")) {
      throw new Error("request detail returned an unexpected fragment");
    }
    body.innerHTML = html;
  } catch {
    if (seq !== logDetailRequestSeq || !isLogDetailDrawerOpen()) {
      return;
    }
    setLogDetailMessage(
      body,
      "Unable to load request details",
      "The connection dropped or the response was invalid. Retry the detail fetch.",
      id,
    );
  } finally {
    clearTimeout(timeout);
    if (logDetailController === controller) {
      logDetailController = null;
    }
  }
}

function openLogDetailDrawer(id, trigger) {
  const root = logDetailRoot();
  const dialog = logDetailDialog();
  if (!root || !dialog || !id) {
    return;
  }
  if (!isLogDetailDrawerOpen()) {
    logDetailReturnFocus = trigger || document.activeElement;
  }
  root.classList.remove("hidden");
  updateBodyScrollLock();
  setLogDetailLoading(root.querySelector("[data-log-detail-body]"));
  if (dialog.focus) {
    dialog.focus({ preventScroll: true });
  }
  loadLogDetail(id);
}

function closeLogDetailDrawer(options = {}) {
  const restoreFocus = options.restoreFocus !== false;
  const root = logDetailRoot();
  if (!root) {
    return;
  }
  root.classList.add("hidden");
  if (logDetailController) {
    logDetailController.abort();
    logDetailController = null;
  }
  logDetailRequestSeq += 1;
  const body = root.querySelector("[data-log-detail-body]");
  if (body) {
    body.replaceChildren();
  }
  updateBodyScrollLock();
  if (restoreFocus && logDetailReturnFocus && logDetailReturnFocus.isConnected && logDetailReturnFocus.focus) {
    logDetailReturnFocus.focus();
  }
  logDetailReturnFocus = null;
}

function trapLogDetailTab(event) {
  const dialog = logDetailDialog();
  const focusable = logDetailFocusable();
  if (focusable.length === 0) {
    event.preventDefault();
    if (dialog && dialog.focus) {
      dialog.focus({ preventScroll: true });
    }
    return;
  }
  const first = focusable[0];
  const last = focusable[focusable.length - 1];
  const active = document.activeElement;
  const inside = dialog && active && dialog.contains(active);
  if (!inside) {
    event.preventDefault();
    (event.shiftKey ? last : first).focus();
    return;
  }
  if (event.shiftKey && (active === first || active === dialog)) {
    event.preventDefault();
    last.focus();
  } else if (!event.shiftKey && active === last) {
    event.preventDefault();
    first.focus();
  }
}

const logsLive = {
  root: null,
  timer: 0,
  filterTimer: 0,
  enabled: true,
  requestSeq: 0,
  lastHTML: "",
  pendingHTML: "",
  pendingNew: 0,
  followTop: true,
  controller: null,
  etag: "",
  stream: null,
  streamConnected: false,
  updatedLabel: "",
};

function logsLiveRoot() {
  return document.querySelector("[data-logs-page]");
}

function stopLogsTimer() {
  if (logsLive.timer) {
    clearTimeout(logsLive.timer);
    logsLive.timer = 0;
  }
}

function abortLogsRequest() {
  if (logsLive.controller) {
    logsLive.controller.abort();
    logsLive.controller = null;
  }
  logsLive.requestSeq += 1;
}

function logsFilterParams(root) {
  const form = root.querySelector("[data-logs-filters]");
  const params = new URLSearchParams();
  if (form) {
    new FormData(form).forEach((value, key) => {
      const text = String(value).trim();
      if (key === "limit" && text === "100") {
        return;
      }
      if (text && text !== "all") {
        params.set(key, text);
      }
    });
  }
  return params;
}

function logsFilterURL(root) {
  const query = logsFilterParams(root).toString();
  const base = root.dataset.logsLiveUrl || "/admin/logs/live";
  return query ? `${base}?${query}` : base;
}

function logsStreamURL(root) {
  const query = logsFilterParams(root).toString();
  const base = root.dataset.logsStreamUrl || "/admin/logs/stream";
  return query ? `${base}?${query}` : base;
}

function closeLogsStream() {
  if (logsLive.stream) {
    const stream = logsLive.stream;
    logsLive.stream = null;
    logsLive.streamConnected = false;
    stream.close();
  }
}

function applyStreamPayload(root, raw) {
  let payload;
  try {
    payload = JSON.parse(raw);
  } catch {
    return;
  }
  if (!payload || typeof payload.html !== "string") {
    return;
  }
  if (payload.etag) {
    logsLive.etag = payload.etag;
  }
  const target = root.querySelector("[data-logs-live]");
  if (!target) {
    return;
  }
  if (logsLive.lastHTML !== payload.html) {
    const scroll = target.querySelector("[data-logs-scroll]");
    const atTop = !scroll || scroll.scrollTop <= 8;
    if (logsLive.followTop || atTop) {
      applyLogsHTML(target, payload.html, false);
      setNewLogsButton(root, 0);
    } else {
      logsLive.pendingHTML = payload.html;
      logsLive.pendingNew = countIncomingNewLogs(payload.html, target);
      setNewLogsButton(root, logsLive.pendingNew || 1);
    }
  }
  markLogsUpdated(root);
  setLogsError(root, false);
  setLogsLiveIndicator(root, logsLive.enabled ? "live" : "paused");
}

function connectLogsStream(root) {
  closeLogsStream();
  if (!root || !logsLive.enabled || typeof window.EventSource !== "function") {
    return false;
  }
  const stream = new EventSource(logsStreamURL(root));
  logsLive.stream = stream;
  stream.addEventListener("open", () => {
    if (logsLive.stream !== stream) {
      return;
    }
    logsLive.streamConnected = true;
    stopLogsTimer();
    setLogsError(root, false);
    setLogsLiveIndicator(root, "live");
  });
  stream.addEventListener("update", (event) => {
    if (logsLive.stream !== stream) {
      return;
    }
    applyStreamPayload(root, event.data);
  });
  stream.addEventListener("error", () => {
    if (logsLive.stream !== stream) {
      return;
    }
    closeLogsStream();
    if (logsLive.root === root && root.isConnected && logsLive.enabled) {
      scheduleLogsRefresh(root);
      refreshLogsLive();
    }
  });
  return true;
}

function syncLogsURL(root) {
  if (!window.history || !window.history.replaceState) {
    return;
  }
  const query = logsFilterParams(root).toString();
  const next = query ? `${window.location.pathname}?${query}` : window.location.pathname;
  const current = `${window.location.pathname}${window.location.search}`;
  if (next !== current) {
    window.history.replaceState(window.history.state, "", next);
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

function markLogsUpdated(root) {
  const stamp = new Date().toLocaleTimeString([], { hour12: false });
  logsLive.updatedLabel = `Updated ${stamp}`;
  const updated = root && root.querySelector("[data-logs-updated]");
  if (updated) {
    updated.textContent = logsLive.updatedLabel;
  }
}

function setLogsError(root, failed) {
  const box = root && root.querySelector("[data-logs-error]");
  if (box) {
    box.classList.toggle("hidden", !failed);
  }
  if (failed) {
    const updated = root && root.querySelector("[data-logs-updated]");
    if (updated) {
      updated.textContent = logsLive.updatedLabel ? `${logsLive.updatedLabel} · disconnected` : "Disconnected";
    }
  } else if (logsLive.updatedLabel) {
    const updated = root && root.querySelector("[data-logs-updated]");
    if (updated) {
      updated.textContent = logsLive.updatedLabel;
    }
  }
}

function setNewLogsButton(root, count) {
  const wrapper = root && root.querySelector("[data-logs-new-logs-wrapper]");
  const label = root && root.querySelector("[data-logs-new-logs-label]");
  if (!wrapper) {
    return;
  }
  if (count > 0) {
    if (label) {
      label.textContent = `${count} new log${count === 1 ? "" : "s"} available ↑`;
    }
    wrapper.classList.remove("hidden");
  } else {
    wrapper.classList.add("hidden");
  }
}

function countIncomingNewLogs(html, target) {
  const current = new Set();
  target.querySelectorAll("[data-log-id]").forEach((node) => {
    current.add(node.dataset.logId);
  });
  const template = document.createElement("template");
  template.innerHTML = html;
  let count = 0;
  template.content.querySelectorAll("[data-log-id]").forEach((node) => {
    if (!current.has(node.dataset.logId)) {
      count += 1;
    }
  });
  return count;
}

function applyLogsHTML(target, html, scrollToTop) {
  const scroll = target.querySelector("[data-logs-scroll]");
  const scrollTop = scrollToTop ? 0 : scroll ? scroll.scrollTop : 0;
  logsLive.lastHTML = html;
  logsLive.pendingHTML = "";
  logsLive.pendingNew = 0;
  target.innerHTML = html;
  const nextScroll = target.querySelector("[data-logs-scroll]");
  if (nextScroll) {
    nextScroll.scrollTop = scrollTop;
  }
}

async function refreshLogsLive(manual = false) {
  const root = logsLiveRoot();
  if (!root || (!logsLive.enabled && !manual) || (!manual && document.hidden)) {
    return false;
  }
  if (!manual && logsLive.streamConnected) {
    return true;
  }
  const target = root.querySelector("[data-logs-live]");
  if (!target) {
    return false;
  }
  if (manual) {
    closeLogsStream();
  }
  abortLogsRequest();
  const seq = ++logsLive.requestSeq;
  const controller = new AbortController();
  logsLive.controller = controller;
  const timeout = setTimeout(() => controller.abort(), 10000);
  try {
    const headers = { Accept: "text/html" };
    if (logsLive.etag) {
      headers["If-None-Match"] = logsLive.etag;
    }
    const response = await fetch(logsFilterURL(root), {
      headers,
      credentials: "same-origin",
      signal: controller.signal,
    });
    if (seq !== logsLive.requestSeq) {
      return false;
    }
    if (response.status === 304) {
      markLogsUpdated(root);
      setLogsError(root, false);
      setLogsLiveIndicator(root, logsLive.enabled ? "live" : "paused");
      return true;
    }
    if (!response.ok || (response.redirected && response.url.includes("/admin/login"))) {
      throw new Error(`logs refresh HTTP ${response.status}`);
    }
    const etag = response.headers.get("ETag");
    if (etag) {
      logsLive.etag = etag;
    }
    const html = await response.text();
    if (seq !== logsLive.requestSeq) {
      return false;
    }
    if (!html.includes("data-logs-live-content")) {
      throw new Error("logs refresh returned an unexpected fragment");
    }
    const scroll = target.querySelector("[data-logs-scroll]");
    const atTop = !scroll || scroll.scrollTop <= 8;
    if (manual) {
      if (logsLive.lastHTML !== html) {
        applyLogsHTML(target, html, true);
      } else {
        logsLive.pendingHTML = "";
        logsLive.pendingNew = 0;
      }
      logsLive.followTop = true;
      setNewLogsButton(root, 0);
    } else if (logsLive.followTop || atTop) {
      if (logsLive.lastHTML !== html) {
        applyLogsHTML(target, html, false);
      }
      setNewLogsButton(root, 0);
    } else if (logsLive.lastHTML !== html && logsLive.pendingHTML !== html) {
      logsLive.pendingHTML = html;
      logsLive.pendingNew = countIncomingNewLogs(html, target);
      setNewLogsButton(root, logsLive.pendingNew || 1);
    }
    markLogsUpdated(root);
    setLogsError(root, false);
    setLogsLiveIndicator(root, logsLive.enabled ? "live" : "paused");
    return true;
  } catch {
    if (seq !== logsLive.requestSeq) {
      return false;
    }
    if (root.isConnected) {
      if (logsLive.enabled) {
        setLogsLiveIndicator(root, "offline");
      }
      setLogsError(root, true);
    }
    return false;
  } finally {
    clearTimeout(timeout);
    if (logsLive.controller === controller) {
      logsLive.controller = null;
    }
    if (manual && seq === logsLive.requestSeq && logsLive.root === root && root.isConnected && logsLive.enabled) {
      connectLogsStream(root);
      scheduleLogsRefresh(root);
    }
  }
}

function scheduleLogsRefresh(root) {
  stopLogsTimer();
  const interval = Math.max(1000, Number(root.dataset.logsRefreshMs) || 2000);
  logsLive.timer = setTimeout(async () => {
    logsLive.timer = 0;
    if (logsLive.root !== root || !root.isConnected || logsLive.streamConnected) {
      return;
    }
    await refreshLogsLive(false);
    if (logsLive.root === root && root.isConnected && logsLive.enabled && !logsLive.streamConnected) {
      scheduleLogsRefresh(root);
    }
  }, interval);
}

function syncLogsAutoRefresh(root) {
  const button = root.querySelector("[data-logs-autorefresh]");
  if (button) {
    button.setAttribute("aria-pressed", logsLive.enabled ? "true" : "false");
  }
  if (logsLive.enabled) {
    connectLogsStream(root);
    scheduleLogsRefresh(root);
    setLogsLiveIndicator(root, "live");
  } else {
    stopLogsTimer();
    abortLogsRequest();
    closeLogsStream();
    setLogsLiveIndicator(root, "paused");
  }
}

function applyPendingLogs(root) {
  if (!logsLive.pendingHTML) {
    return;
  }
  const target = root.querySelector("[data-logs-live]");
  if (!target) {
    return;
  }
  stopLogsTimer();
  logsLive.requestSeq += 1;
  abortLogsRequest();
  applyLogsHTML(target, logsLive.pendingHTML, true);
  logsLive.followTop = true;
  setNewLogsButton(root, 0);
  markLogsUpdated(root);
  setLogsError(root, false);
  setLogsLiveIndicator(root, logsLive.enabled ? "live" : "paused");
  if (logsLive.enabled && !logsLive.streamConnected) {
    scheduleLogsRefresh(root);
  }
}

function initLogsLive() {
  const root = logsLiveRoot();
  if (!root) {
    stopLogsTimer();
    abortLogsRequest();
    closeLogsStream();
    closeLogDetailDrawer({ restoreFocus: false });
    logsLive.root = null;
    logsLive.lastHTML = "";
    logsLive.pendingHTML = "";
    logsLive.pendingNew = 0;
    logsLive.updatedLabel = "";
    return;
  }
  if (logsLive.root === root) {
    return;
  }
  stopLogsTimer();
  abortLogsRequest();
  closeLogsStream();
  closeLogDetailDrawer({ restoreFocus: false });
  logsLive.root = root;
  logsLive.enabled = true;
  logsLive.requestSeq += 1;
  logsLive.lastHTML = "";
  logsLive.etag = "";
  logsLive.pendingHTML = "";
  logsLive.pendingNew = 0;
  logsLive.followTop = true;
  logsLive.updatedLabel = "";
  syncLogsAutoRefresh(root);
}

document.addEventListener("click", (event) => {
  const target = event.target;
  if (!target || !target.closest) {
    return;
  }
  const detailTrigger = target.closest("[data-log-detail]");
  if (detailTrigger) {
    event.preventDefault();
    openLogDetailDrawer(detailTrigger.getAttribute("data-log-detail"), detailTrigger);
    return;
  }
  const closeDetail = target.closest("[data-close-log-detail]");
  if (closeDetail) {
    event.preventDefault();
    closeLogDetailDrawer();
    return;
  }
  const retryDetail = target.closest("[data-log-detail-retry]");
  if (retryDetail) {
    event.preventDefault();
    loadLogDetail(retryDetail.getAttribute("data-log-detail-retry"));
    return;
  }
  const toggle = target.closest("[data-logs-autorefresh]");
  if (toggle) {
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
    return;
  }
  const retry = target.closest("[data-logs-retry]");
  if (retry) {
    event.preventDefault();
    refreshLogsLive(true);
    return;
  }
  const newLogs = target.closest("[data-logs-new-logs]");
  if (newLogs) {
    const root = logsLiveRoot();
    if (!root) {
      return;
    }
    event.preventDefault();
    applyPendingLogs(root);
    return;
  }
  const showAll = target.closest("[data-logs-show-all]");
  if (showAll) {
    const root = logsLiveRoot();
    if (!root) {
      return;
    }
    event.preventDefault();
    const limitInput = root.querySelector("[data-logs-limit]");
    if (limitInput) {
      limitInput.value = "500";
    }
    syncLogsURL(root);
    refreshLogsLive(true);
  }
});

document.addEventListener("input", (event) => {
  const target = event.target;
  if (!target || !target.matches || !target.matches('[data-logs-filter="query"]')) {
    return;
  }
  const root = logsLiveRoot();
  if (!root) {
    return;
  }
  syncLogsURL(root);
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
  if (!target || !target.matches || !target.matches('[data-logs-filter="provider"], [data-logs-filter="protocol"], [data-logs-filter="status"]')) {
    return;
  }
  const root = logsLiveRoot();
  if (!root) {
    return;
  }
  syncLogsURL(root);
  if (logsLive.filterTimer) {
    clearTimeout(logsLive.filterTimer);
    logsLive.filterTimer = 0;
  }
  refreshLogsLive(true);
});

document.addEventListener("submit", (event) => {
  const form = event.target;
  if (!form || !form.matches || !form.matches("[data-logs-filters]")) {
    return;
  }
  const root = logsLiveRoot();
  if (!root) {
    return;
  }
  event.preventDefault();
  syncLogsURL(root);
  refreshLogsLive(true);
});

document.addEventListener(
  "scroll",
  (event) => {
    const target = event.target;
    if (!target || !target.matches || !target.matches("[data-logs-scroll]")) {
      return;
    }
    logsLive.followTop = target.scrollTop <= 8;
    if (logsLive.followTop && logsLive.pendingHTML) {
      const root = logsLiveRoot();
      if (root) {
        applyPendingLogs(root);
      }
    }
  },
  true,
);

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", initLogsLive);
} else {
  initLogsLive();
}
document.addEventListener("htmx:after:swap", initLogsLive);
document.addEventListener("htmx:after:settle", initLogsLive);
document.addEventListener("htmx:after:history:restore", initLogsLive);
document.addEventListener("visibilitychange", () => {
  if (!document.hidden && logsLive.enabled && !logsLive.streamConnected) {
    refreshLogsLive();
  }
});
