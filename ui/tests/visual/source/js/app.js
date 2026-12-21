// ONRISE Runtime UI mockup — small app behaviors. No inline handlers (CSP: default-src 'self').

// Apply saved/system theme before paint, so there is no flash of the wrong mode.
// basecoat.min.js (loaded later) owns .dark on <html> after this; it reads the
// same "themeMode" key so the two stay in sync.
(function () {
  try {
    // ?theme=dark|light overrides storage/system preference — used only to capture
    // both modes from a headless browser for this mockup's screenshots.
    var forced = new URLSearchParams(location.search).get("theme");
    var saved = localStorage.getItem("themeMode");
    var dark = forced ? forced === "dark" : saved ? saved === "dark" : window.matchMedia("(prefers-color-scheme: dark)").matches;
    document.documentElement.classList.toggle("dark", dark);
  } catch (e) {
    /* storage unavailable (e.g. file:// in some browsers) — fall back to light */
  }
})();

document.addEventListener("DOMContentLoaded", function () {
  // Theme toggle
  var themeBtn = document.getElementById("theme-toggle");
  if (themeBtn) {
    themeBtn.addEventListener("click", function () {
      if (window.basecoat && window.basecoat.theme) {
        window.basecoat.theme.toggle();
      }
    });
  }

  // Sidebar collapse to icon rail
  var sidebar = document.getElementById("app-sidebar");
  var sidebarToggle = document.getElementById("sidebar-toggle");
  if (sidebar && sidebarToggle) {
    var restoreCollapsed = false;
    try {
      restoreCollapsed = localStorage.getItem("sidebarCollapsed") === "true";
    } catch (e) {}
    if (restoreCollapsed) sidebar.setAttribute("data-collapsed", "true");
    sidebarToggle.setAttribute("aria-expanded", String(!restoreCollapsed));

    sidebarToggle.addEventListener("click", function () {
      var collapsed = sidebar.getAttribute("data-collapsed") === "true";
      sidebar.setAttribute("data-collapsed", String(!collapsed));
      sidebarToggle.setAttribute("aria-expanded", String(collapsed));
      try {
        localStorage.setItem("sidebarCollapsed", String(!collapsed));
      } catch (e) {}
    });
  }

  // Row density toggle (Comfortable / Compact)
  var densityButtons = document.querySelectorAll("[data-density-option]");
  if (densityButtons.length) {
    var root = document.documentElement;
    var applyDensity = function (value) {
      root.setAttribute("data-density", value);
      densityButtons.forEach(function (btn) {
        btn.setAttribute("aria-pressed", String(btn.getAttribute("data-density-option") === value));
      });
      try {
        localStorage.setItem("rowDensity", value);
      } catch (e) {}
    };
    var saved = "comfortable";
    try {
      saved = localStorage.getItem("rowDensity") || "comfortable";
    } catch (e) {}
    applyDensity(saved);
    densityButtons.forEach(function (btn) {
      btn.addEventListener("click", function () {
        applyDensity(btn.getAttribute("data-density-option"));
      });
    });
  }

  // Native <dialog> open/close, wired without inline handlers
  document.querySelectorAll("[data-dialog-open]").forEach(function (trigger) {
    trigger.addEventListener("click", function () {
      var dialog = document.getElementById(trigger.getAttribute("data-dialog-open"));
      if (dialog) dialog.showModal();
    });
  });
  document.querySelectorAll("[data-dialog-close]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var dialog = btn.closest("dialog");
      if (dialog) dialog.close();
    });
  });
  document.querySelectorAll("dialog").forEach(function (dialog) {
    dialog.addEventListener("pointerdown", function (event) {
      dialog.dataset.backdropPress = String(event.target === dialog);
    });
    dialog.addEventListener("click", function (event) {
      if (event.target === dialog && dialog.dataset.backdropPress === "true") dialog.close();
    });
  });

  // Mock approve/reject actions: this is a static mockup, so just acknowledge the click.
  var approveBtn = document.getElementById("approve-action");
  if (approveBtn) {
    approveBtn.addEventListener("click", function () {
      approveBtn.disabled = true;
      approveBtn.textContent = "Approved";
      var rejectBtn = document.getElementById("reject-action-trigger");
      if (rejectBtn) rejectBtn.disabled = true;
    });
  }
  var rejectForm = document.getElementById("reject-form");
  if (rejectForm) {
    rejectForm.addEventListener("submit", function (event) {
      event.preventDefault();
      var dialog = document.getElementById("reject-dialog");
      if (dialog) dialog.close();
      var approveBtn2 = document.getElementById("approve-action");
      if (approveBtn2) approveBtn2.disabled = true;
      var rejectTrigger = document.getElementById("reject-action-trigger");
      if (rejectTrigger) {
        rejectTrigger.disabled = true;
        rejectTrigger.textContent = "Rejected";
      }
    });
  }
});
