(function () {
  try {
    var theme = localStorage.getItem("kokekokkor:theme") || "mocha";
    var density = localStorage.getItem("kokekokkor:density") || "comfortable";
    var root = document.documentElement;
    root.dataset.theme = theme;
    root.dataset.density = density;
    root.style.colorScheme = theme === "latte" ? "light" : "dark";
  } catch (error) {
    // localStorage can be unavailable; defaults remain in the document.
  }
})();
