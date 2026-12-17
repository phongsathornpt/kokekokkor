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

document.addEventListener("click", (event) => {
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

document.addEventListener("keydown", (event) => {
  if (event.key === "Escape") {
    clearAlerts();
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
  const ctx = event.detail && event.detail.ctx;
  if (ctx && ctx.target === document.body) {
    clearAlerts();
  }
});
