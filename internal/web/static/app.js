// Shared page behaviour: the tenant picker at the top of the sidebar
// switches as soon as another tenant is chosen, like a Keycloak realm, so its
// submit button is only the no-script fallback.
(function () {
  "use strict";
  var form = document.getElementById("tenant");
  if (!form) return;
  form.classList.add("auto");
  var sel = form.querySelector("select");
  sel.addEventListener("change", function () { form.requestSubmit ? form.requestSubmit() : form.submit(); });
})();
