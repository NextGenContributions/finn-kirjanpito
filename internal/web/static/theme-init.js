(function () {
  var root = document.documentElement;
  var match = document.cookie.match(/(?:^|;\s*)fk_theme=([^;]*)/);
  var mode = match ? match[1] : root.getAttribute("data-theme") || "system";
  if (["light", "dark", "system"].indexOf(mode) < 0) mode = "system";
  root.setAttribute("data-theme", mode);
  root.setAttribute("data-resolved-theme", mode === "system" ? (window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light") : mode);
}());
