document.addEventListener("click", (event) => {
  const dismiss = event.target.closest("[data-dismiss-alert]");
  if (dismiss) {
    const alerts = document.getElementById("admin-alerts");
    if (alerts) {
      alerts.innerHTML = "";
    }
    return;
  }

  const navLink = event.target.closest("header details a");
  if (navLink) {
    const details = navLink.closest("details");
    if (details) {
      details.removeAttribute("open");
    }
  }
});

document.addEventListener("keydown", (event) => {
  if (event.key === "Escape") {
    const alerts = document.getElementById("admin-alerts");
    if (alerts && alerts.innerHTML !== "") {
      alerts.innerHTML = "";
    }
  }
});

document.addEventListener("htmx:afterSwap", (event) => {
  if (event.detail && event.detail.target && event.detail.target.tagName === "BODY") {
    const alerts = document.getElementById("admin-alerts");
    if (alerts) {
      alerts.innerHTML = "";
    }
  }
});
