(function () {
  var THEME_COLORS = {
    mocha: "#11111b",
    macchiato: "#181926",
    frappe: "#232634",
    latte: "#dce0e8",
  };
  try {
    var stored = localStorage.getItem("kokekokkor:theme") || "mocha";
    var theme = Object.prototype.hasOwnProperty.call(THEME_COLORS, stored) ? stored : "mocha";
    var density = localStorage.getItem("kokekokkor:density") || "comfortable";
    var root = document.documentElement;
    root.dataset.theme = theme;
    root.dataset.density = density;
    root.style.colorScheme = theme === "latte" ? "light" : "dark";
    root.classList.toggle("dark", theme !== "latte");
    var meta = document.querySelector('meta[name="theme-color"]');
    if (meta) {
      meta.setAttribute("content", THEME_COLORS[theme]);
    }
  } catch (error) {
    // localStorage can be unavailable; defaults remain in the document.
  }
})();
