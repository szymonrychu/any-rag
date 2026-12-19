(function () {
  "use strict";
  var key = "any.theme.v1";
  try {
    var t = new URLSearchParams(location.search).get("theme");
    if (t === "epaper") localStorage.setItem(key, "epaper");
    else if (t === "standard") localStorage.removeItem(key);
    if (localStorage.getItem(key) === "epaper") document.documentElement.dataset.contrast = "epaper";
  } catch (e) {}
})();
