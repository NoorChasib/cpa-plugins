package plugin

// The resource always serves the same account-free shell. Only a remembered
// console key or an explicit proxy sign-in may start the same-origin upgrade.
// A keyless automatic request would count against CPA's failed-login limit.
const resourceBootstrapScript = `
(function loadStatus(useProxy) {
	"use strict";
	var note = document.getElementById("reset-priority-session-note");
	function showNote(text) {
		if (note) {
			note.textContent = text;
		}
	}
	var auth = window.resetPriorityAuth;
	if (!auth || typeof window.fetch !== "function") {
		return;
	}
	var headers = auth.authHeaders({});
	if (!headers.Authorization && !useProxy) {
		// A keyless request counts as a failed login on a direct CPA host.
		if (note) {
			showNote("To see full status, sign in to the management console with Remember password enabled and reload. ");
			var button = document.createElement("button");
			button.type = "button";
			button.textContent = "Use reverse proxy sign-in";
			button.addEventListener("click", function () { loadStatus(true); }, { once: true });
			note.appendChild(button);
		}
		return;
	}
	showNote("Checking for a same-origin management session…");
	fetch(auth.managementPath("/status/html") + location.search, {
		credentials: "same-origin",
		headers: headers
	})
		.then(function (resp) {
			if (resp.status === 401 || resp.status === 403) {
				throw new Error("unauthenticated");
			}
			if (!resp.ok) {
				throw new Error("HTTP " + resp.status);
			}
			var type = resp.headers.get("Content-Type") || "";
			if (type.indexOf("text/html") !== 0) {
				throw new Error("unexpected content type");
			}
			return resp.text();
		})
		.then(function (html) {
			document.open();
			document.write(html);
			document.close();
		})
		.catch(function (err) {
			if (err && err.message === "unauthenticated") {
				showNote("No same-origin management session was found, so only this public shell is shown. Sign in to the management console served from this origin (with the management key remembered) and reload, or use the authenticated management API directly.");
			} else {
				showNote("Could not load the authenticated status view (" + (err && err.message ? err.message : "error") + "); showing the public shell.");
			}
		});
})();
`

var staticStatusPage = []byte(`<!doctype html><html><head><meta charset="utf-8"><title>Reset Priority</title><style>body{font-family:system-ui,sans-serif;margin:2rem;max-width:48rem;color:#1f2933}p{line-height:1.5}.meta{color:#475467;font-size:.9rem}code{background:#f3f4f6;padding:.1rem .3rem;border-radius:.2rem}</style></head><body><h1>Reset Priority</h1><p data-reset-priority-status="ready">The plugin resource is available.</p><p>This public page is a read-only shell. Complete operational details are available only through the authenticated management API. A management key remembered on this origin loads full status automatically. If your reverse proxy supplies authentication, use the sign-in button below.</p><p class="meta">Use authenticated <code>GET /v0/management/plugins/reset-priority/status</code> to view complete status as JSON, or the authenticated browser view at <code>GET /v0/management/plugins/reset-priority/status/html</code>. Dry-run configuration recommended for initial validation.</p><p class="meta" id="reset-priority-session-note"></p><script>` + browserAuthScript + resourceBootstrapScript + `</script></body></html>`)
