// ONRISE-authored client-side scripts (theme boot, sidebar collapse persistence).

(function () {
	"use strict";

	// Guards against this script running twice on one page (e.g. a
	// component gallery that renders both a full page head and, inside
	// its body, a standalone example of that same head component):
	// without it, a second run would attach a second click listener to
	// each toggle, so one click would fire both and cancel out.
	if (window.__onriseAppJsLoaded) {
		return;
	}
	window.__onriseAppJsLoaded = true;

	var THEME_KEY = "onrise-theme";
	var DENSITY_KEY = "onrise-density";
	var SIDEBAR_COLLAPSED_KEY = "onrise-sidebar-collapsed";

	function resolveTheme() {
		var params = new URLSearchParams(window.location.search);
		var forced = params.get("theme");
		if (forced === "light" || forced === "dark") {
			return forced;
		}
		var stored = window.localStorage.getItem(THEME_KEY);
		if (stored === "light" || stored === "dark") {
			return stored;
		}
		return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
	}

	function applyTheme(theme) {
		document.documentElement.classList.toggle("dark", theme === "dark");
	}

	// Runs synchronously, before first paint, so the theme never flashes.
	applyTheme(resolveTheme());

	function applySidebarCollapsed(sidebar, collapsed) {
		sidebar.setAttribute("data-collapsed", collapsed ? "true" : "false");
		var toggle = sidebar.querySelector(".sidebar-collapse-toggle");
		if (toggle) {
			toggle.setAttribute("aria-label", collapsed ? "Expand sidebar" : "Collapse sidebar");
		}
	}

	function initSidebar() {
		var sidebar = document.querySelector(".sidebar");
		if (!sidebar) {
			return;
		}

		var stored = window.localStorage.getItem(SIDEBAR_COLLAPSED_KEY);
		if (stored === "true" || stored === "false") {
			applySidebarCollapsed(sidebar, stored === "true");
		}

		var toggle = sidebar.querySelector(".sidebar-collapse-toggle");
		if (toggle) {
			toggle.addEventListener("click", function () {
				var collapsed = sidebar.getAttribute("data-collapsed") !== "true";
				applySidebarCollapsed(sidebar, collapsed);
				window.localStorage.setItem(SIDEBAR_COLLAPSED_KEY, collapsed ? "true" : "false");
			});
		}
	}

	function initThemeToggle() {
		var toggle = document.querySelector('[data-action="toggle-theme"]');
		if (!toggle) {
			return;
		}
		toggle.addEventListener("click", function () {
			var next = document.documentElement.classList.contains("dark") ? "light" : "dark";
			applyTheme(next);
			window.localStorage.setItem(THEME_KEY, next);
		});
	}

	function applyDensity(density) {
		document.documentElement.setAttribute("data-density", density);
	}

	function initDensityToggle() {
		var toggle = document.querySelector('[data-action="toggle-density"]');
		if (!toggle) {
			return;
		}

		var stored = window.localStorage.getItem(DENSITY_KEY);
		applyDensity(stored === "compact" ? "compact" : "comfortable");

		toggle.addEventListener("click", function () {
			var next = document.documentElement.getAttribute("data-density") === "compact" ? "comfortable" : "compact";
			applyDensity(next);
			window.localStorage.setItem(DENSITY_KEY, next);
		});
	}

	// Opens/closes every native <dialog> wired with data-action="open-dialog"
	// / data-dialog-target, and returns keyboard focus to the element that
	// had it when the dialog opened. Escape closes a native <dialog> by
	// itself (browser default) and still fires "close", so no separate key
	// handler is needed for that path.
	function initDialogs() {
		var openers = document.querySelectorAll('[data-action="open-dialog"]');
		for (var i = 0; i < openers.length; i++) {
			(function (opener) {
				opener.addEventListener("click", function () {
					var dialog = document.getElementById(opener.getAttribute("data-dialog-target"));
					if (!dialog) {
						return;
					}
					dialog.__opener = document.activeElement;
					dialog.showModal();
				});
			})(openers[i]);
		}

		var dialogs = document.querySelectorAll("dialog");
		for (var j = 0; j < dialogs.length; j++) {
			(function (dialog) {
				dialog.addEventListener("close", function () {
					if (dialog.__opener) {
						dialog.__opener.focus();
					}
				});
				var closers = dialog.querySelectorAll('[data-action="close-dialog"]');
				for (var k = 0; k < closers.length; k++) {
					closers[k].addEventListener("click", function () {
						dialog.close();
					});
				}
			})(dialogs[j]);
		}
	}

	document.addEventListener("DOMContentLoaded", function () {
		initSidebar();
		initThemeToggle();
		initDensityToggle();
		initDialogs();
	});
})();
