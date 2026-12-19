// ONRISE-authored client-side scripts (theme boot, sidebar collapse persistence).

(function () {
	"use strict";

	var SIDEBAR_COLLAPSED_KEY = "onrise-sidebar-collapsed";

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

	document.addEventListener("DOMContentLoaded", initSidebar);
})();
