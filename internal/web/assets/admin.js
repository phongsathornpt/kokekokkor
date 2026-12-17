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
    "rounded-xl border border-[#a6e3a1]/30 bg-[#a6e3a1]/10 p-3.5 text-xs text-[#cdd6f4] shadow-2xl shadow-[#11111b]/60";
  wrap.setAttribute("data-alert-banner", "");
  wrap.setAttribute("data-flash-success", "");

  const row = document.createElement("div");
  row.className = "flex items-start justify-between gap-3";

  const alert = document.createElement("div");
  alert.className = "alert flex-1 leading-relaxed text-[#a6e3a1]";
  alert.setAttribute("role", "status");
  alert.textContent = message;

  const button = document.createElement("button");
  button.type = "button";
  button.setAttribute("data-dismiss-alert", "");
  button.setAttribute("aria-label", "Dismiss notification");
  button.className =
    "shrink-0 rounded-md px-1.5 py-0.5 text-base leading-none text-[#a6e3a1]/80 transition hover:bg-[#a6e3a1]/15 hover:text-[#a6e3a1]";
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

function setDrawerOpen(open) {
  const drawer = document.getElementById("mobile-nav");
  if (!drawer) {
    return;
  }
  const trigger = document.querySelector('[data-open-drawer="mobile-nav"]');
  if (open) {
    drawerReturnFocus = document.activeElement;
    drawer.classList.remove("hidden");
    document.body.classList.add("overflow-hidden");
    if (trigger) {
      trigger.setAttribute("aria-expanded", "true");
    }
    const close = drawer.querySelector("[data-drawer-close]");
    if (close && close.focus) {
      close.focus();
    }
  } else {
    drawer.classList.add("hidden");
    document.body.classList.remove("overflow-hidden");
    if (trigger) {
      trigger.setAttribute("aria-expanded", "false");
    }
    if (drawerReturnFocus && drawerReturnFocus.focus) {
      drawerReturnFocus.focus();
    }
    drawerReturnFocus = null;
  }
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
      setHidden(entry.editor, true);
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
    const panel = document.getElementById("add-provider-panel");
    if (panel) {
      panel.setAttribute("open", "");
      panel.scrollIntoView({ behavior: "smooth", block: "center" });
      const input = panel.querySelector('input[name="provider_id"]');
      if (input) {
        input.focus({ preventScroll: true });
      }
    }
    return;
  }

  const editToggle = event.target.closest("[data-toggle-editor]");
  if (editToggle) {
    const id = editToggle.getAttribute("data-toggle-editor");
    const editor = document.getElementById(`provider-editor-${id}`);
    if (editor) {
      const open = editor.classList.toggle("hidden") === false;
      document.querySelectorAll("[data-toggle-editor]").forEach((button) => {
        if (button.getAttribute("data-toggle-editor") === id) {
          button.setAttribute("aria-expanded", open ? "true" : "false");
        }
      });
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
    clearAlerts();
    setDrawerOpen(false);
    document.querySelectorAll("header details[open]").forEach((details) => {
      details.removeAttribute("open");
    });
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
  }
});
