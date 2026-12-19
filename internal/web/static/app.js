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

	// selectTab makes tab the only selected, focused tab within container
	// (a .tabs element) and shows only its panel — the WAI-ARIA Tabs
	// pattern's automatic-activation behaviour.
	function selectTab(container, tab) {
		var tabs = container.querySelectorAll('[role="tab"]');
		for (var i = 0; i < tabs.length; i++) {
			var selected = tabs[i] === tab;
			tabs[i].setAttribute("aria-selected", selected ? "true" : "false");
			tabs[i].setAttribute("tabindex", selected ? "0" : "-1");
			var panel = document.getElementById(tabs[i].getAttribute("aria-controls"));
			if (panel) {
				panel.hidden = !selected;
			}
		}
	}

	// Drives every .tabs container: a focused tab's native click (fired by
	// both Enter and Space on a <button>) selects it, and ArrowLeft/
	// ArrowRight move focus among tabs, wrapping at the ends, and select
	// the newly focused tab too (automatic activation).
	function initTabs() {
		var containers = document.querySelectorAll(".tabs");
		for (var c = 0; c < containers.length; c++) {
			(function (container) {
				var tabs = container.querySelectorAll('[role="tab"]');
				for (var i = 0; i < tabs.length; i++) {
					(function (tab) {
						tab.addEventListener("click", function () {
							selectTab(container, tab);
						});
					})(tabs[i]);
				}

				var tablist = container.querySelector('[role="tablist"]');
				if (!tablist) {
					return;
				}
				tablist.addEventListener("keydown", function (event) {
					if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") {
						return;
					}
					event.preventDefault();
					var current = Array.prototype.indexOf.call(tabs, document.activeElement);
					if (current === -1) {
						return;
					}
					var delta = event.key === "ArrowRight" ? 1 : -1;
					var next = tabs[(current + delta + tabs.length) % tabs.length];
					next.focus();
					selectTab(container, next);
				});
			})(containers[c]);
		}
	}

	document.addEventListener("DOMContentLoaded", function () {
		initSidebar();
		initThemeToggle();
		initDensityToggle();
		initDialogs();
		initTabs();
	});
})();
