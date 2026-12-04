// Key page editing: the Edit button swaps a row (or the string value) into its
// form and Cancel swaps it back or clears the confirm panel. htmx posts the
// forms (the CSRF header comes from hx-headers on the body). Loaded as an
// external file because the CSP forbids inline scripts.
(function () {
  "use strict";

  // scopeOf returns the row or block an Edit/Cancel button belongs to.
  function scopeOf(el) {
    return el.closest("[data-edit-scope]");
  }

  // setEditing shows the scope's form and hides its read-only cell, or the reverse.
  function setEditing(scope, on) {
    scope.querySelectorAll(".edit-form").forEach(function (f) { f.hidden = !on; });
    scope.querySelectorAll(".cell-view, [data-edit-open]").forEach(function (v) { v.hidden = on; });
    if (on) {
      var field = scope.querySelector(".edit-form textarea, .edit-form input[type=text], .edit-form input:not([type=hidden])");
      if (field) field.focus();
    }
  }

  document.addEventListener("click", function (e) {
    var t = e.target instanceof Element ? e.target : null;
    if (!t) return;
    var open = t.closest("[data-edit-open]");
    if (open) {
      var scope = scopeOf(open);
      if (scope) setEditing(scope, true);
      return;
    }
    var cancel = t.closest("[data-edit-cancel]");
    if (!cancel) return;
    var panel = cancel.closest("#edit-panel");
    if (panel) {
      panel.textContent = "";
      return;
    }
    var owner = scopeOf(cancel);
    if (owner) setEditing(owner, false);
  });

  // The new-key form shows only the first-element fields of the chosen type.
  // A hidden fieldset is also disabled, so its fields are not submitted.
  document.addEventListener("change", function (e) {
    var sel = e.target instanceof Element ? e.target.closest("[data-new-key-type]") : null;
    if (!sel || !sel.form) return;
    sel.form.querySelectorAll("[data-new-key-for]").forEach(function (fs) {
      var on = fs.getAttribute("data-new-key-for") === sel.value;
      fs.hidden = !on;
      fs.disabled = !on;
    });
  });

  // htmx does not swap error statuses; the edit routes answer 4xx with a
  // message fragment that must be shown.
  document.body.addEventListener("htmx:beforeSwap", function (e) {
    var cfg = e.detail.requestConfig;
    if (cfg && cfg.path && cfg.path.indexOf("/key/") === 0 && e.detail.xhr.status >= 400 && e.detail.xhr.status < 500) {
      e.detail.shouldSwap = true;
      e.detail.isError = false;
    }
  });
})();
