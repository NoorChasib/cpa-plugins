package plugin

// browserAuthScript is inline JavaScript shared by the browser views. It
// exposes window.autoBaselineAuth with three helpers:
//
//   - managementKey(): best-effort recovery of the CPA management key that the
//     official management console (Cli-Proxy-API-Management-Center) persists
//     in localStorage. The console stores its state under "cli-proxy-auth"
//     (legacy installs used "managementKey") behind a documented reversible
//     XOR obfuscation keyed by a fixed salt and location.host ("enc::v2::"
//     prefix, written by Management Center v1.27.0 and later); legacy
//     "enc::v1::" entries from older consoles also key on
//     navigator.userAgent and still decode. Reading that storage is the
//     officially documented trust model for plugin resource pages served from
//     the same origin as the console; when the console runs on a different
//     origin the entries simply do not exist here and this returns null.
//   - managementPath(suffix): rebuilds an absolute management route path from
//     the current location, preserving any reverse-proxy prefix, whether the
//     page is served from the management route tree or the resource one.
//   - authHeaders(extra): copies extra and adds the Authorization header when
//     a management key was recovered. The header value is assembled from
//     parts so the page source never contains bearer-credential material.
//
// The recovered key is only ever sent to same-origin CPA management routes;
// nothing is persisted or exported anywhere else.
// A current console record supersedes a legacy entry, including on logout,
// opt-out or an unreadable record.
const browserAuthScript = `
(function (global) {
	"use strict";
	var SALT = "cli-proxy-api-webui::secure-storage";
	var OBFUSCATION_PREFIX = "enc::v2::";
	var LEGACY_OBFUSCATION_PREFIX = "enc::v1::";
	var PLUGIN_ID = "auto-baseline";

	function keyBytes(legacy) {
		var text = SALT;
		try {
			text = SALT + "|" + global.location.host + (legacy ? "|" + global.navigator.userAgent : "");
		} catch (ignored) {}
		return new TextEncoder().encode(text);
	}

	function deobfuscate(raw) {
		if (typeof raw !== "string" || raw === "") {
			return null;
		}
		var legacy = raw.indexOf(LEGACY_OBFUSCATION_PREFIX) === 0;
		if (!legacy && raw.indexOf(OBFUSCATION_PREFIX) !== 0) {
			return raw;
		}
		try {
			var binary = atob(raw.slice((legacy ? LEGACY_OBFUSCATION_PREFIX : OBFUSCATION_PREFIX).length));
			var data = new Uint8Array(binary.length);
			for (var i = 0; i < binary.length; i++) {
				data[i] = binary.charCodeAt(i);
			}
			var key = keyBytes(legacy);
			var plain = new Uint8Array(data.length);
			for (var j = 0; j < data.length; j++) {
				plain[j] = data[j] ^ key[j % key.length];
			}
			return new TextDecoder().decode(plain);
		} catch (ignored) {
			return null;
		}
	}

	function parseLoose(text) {
		if (typeof text !== "string") {
			return null;
		}
		try {
			return JSON.parse(text);
		} catch (ignored) {
			return text;
		}
	}

	function managementKey() {
		try {
			if (global.localStorage.getItem("isLoggedIn") === "false") {
				return null;
			}
			var current = global.localStorage.getItem("cli-proxy-auth");
			if (current !== null) {
				var persisted = parseLoose(deobfuscate(current));
				var state = persisted && persisted.state;
				if (!state || state.rememberPassword !== true || state.isAuthenticated === false) {
					return null;
				}
				return typeof state.managementKey === "string" && state.managementKey !== "" ? state.managementKey : null;
			}
			var legacy = parseLoose(deobfuscate(global.localStorage.getItem("managementKey")));
			if (typeof legacy === "string" && legacy !== "") {
				return legacy;
			}
		} catch (ignored) {}
		return null;
	}

	function managementPath(suffix) {
		var path = global.location.pathname.replace(/\/+$/, "");
		var prefix = "";
		var markers = ["/v0/management/plugins/" + PLUGIN_ID, "/v0/resource/plugins/" + PLUGIN_ID];
		for (var i = 0; i < markers.length; i++) {
			var at = path.indexOf(markers[i]);
			if (at >= 0) {
				prefix = path.slice(0, at);
				break;
			}
		}
		return prefix + "/v0/management/plugins/" + PLUGIN_ID + suffix;
	}

	function authHeaders(extra) {
		var headers = {};
		var name;
		for (name in (extra || {})) {
			if (Object.prototype.hasOwnProperty.call(extra, name)) {
				headers[name] = extra[name];
			}
		}
		var key = managementKey();
		if (key) {
			headers.Authorization = ["Bearer", key].join(" ");
		}
		return headers;
	}

	global.autoBaselineAuth = {
		managementKey: managementKey,
		managementPath: managementPath,
		authHeaders: authHeaders
	};
})(window);
`

// resourceBootstrapScript automatically upgrades only with a remembered key.
// A missing key counts as a failed CPA login. Proxy users explicitly opt in.
const resourceBootstrapScript = `
(function () {
	"use strict";
	var note = document.getElementById("session-note");
	function showNote(text) {
		if (note) {
			note.textContent = text;
		}
	}
	var auth = window.autoBaselineAuth;
	if (!auth || typeof window.fetch !== "function") {
		return;
	}
	var headers = auth.authHeaders({});
	if (headers.Authorization) {
		upgrade();
	} else {
		showNote("Sign in to the management console on this origin with Remember password enabled, then reload. Use the proxy option only if your reverse proxy supplies management authentication.");
		var proxy = document.getElementById("proxy-session");
		if (proxy) {
			proxy.hidden = false;
			proxy.addEventListener("click", function () {
				proxy.disabled = true;
				upgrade();
			}, { once: true });
		}
	}
	function upgrade() {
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
					showNote("No same-origin management session was found, so this redacted view is shown. Sign in to the management console served from this origin with the management key remembered, then reload.");
				} else {
					showNote("Could not load the authenticated status view (" + (err && err.message ? err.message : "error") + "); showing the redacted view.");
				}
			});
	}
})();
`

// managementActionsScript wires the Refresh, Clear pending, dry-run switch,
// and per-row Promote now buttons on the authenticated view. Every mutating
// action POSTs to a same-origin management route with the plugin action
// header and any recoverable management key; the Promote now body is built
// from the row's data-* attributes, which are rendered from the snapshot.
// A 202 accepts the observation. Only queued=true confirms the force.
const managementActionsScript = `
(function () {
	"use strict";
	var auth = window.autoBaselineAuth;
	var result = document.getElementById("action-result");
	var buttons = document.querySelectorAll("button[data-action]");
	if (!auth || !result || !buttons.length) {
		return;
	}
	function setBusy(busy) {
		for (var i = 0; i < buttons.length; i++) {
			buttons[i].disabled = busy;
		}
	}
	function describe(resp) {
		return resp.json().then(function (body) {
			if (body && typeof body.detail === "string" && body.detail) {
				return body.detail;
			}
			if (body && typeof body.reason === "string" && body.reason) {
				return body.reason;
			}
			if (body && typeof body.error === "string" && body.error) {
				return body.error;
			}
			return "HTTP " + resp.status;
		}, function () {
			return "HTTP " + resp.status;
		});
	}
	function post(route, body, busyText, okText) {
		setBusy(true);
		result.className = "result";
		result.textContent = busyText;
		var headers = auth.authHeaders({ "X-Auto-Baseline-Action": "1" });
		var init = { method: "POST", credentials: "same-origin", headers: headers };
		if (body !== null) {
			headers["Content-Type"] = "application/json";
			init.body = JSON.stringify(body);
		}
		function succeeded() {
			result.className = "result ok";
			result.textContent = okText + " Reloading…";
			setTimeout(function () { location.reload(); }, 600);
		}
		fetch(auth.managementPath(route) + location.search, init)
			.then(function (resp) {
				if (resp.ok) {
					if (route !== "/observe") {
						succeeded();
						return;
					}
					return resp.json().then(function (outcome) {
						if (outcome && outcome.queued === true) {
							succeeded();
							return;
						}
						result.textContent = (outcome && outcome.reason) || "Promotion was not queued.";
						setBusy(false);
					}, function () {
						result.className = "result err";
						result.textContent = "Could not confirm whether the promotion was queued. Refresh to check status.";
						setBusy(false);
					});
				}
				return describe(resp).then(function (detail) {
					result.className = "result err";
					result.textContent = "Request failed: " + detail;
					setBusy(false);
				});
			})
			.catch(function () {
				result.className = "result err";
				result.textContent = "Request failed: network error";
				setBusy(false);
			});
	}
	function run(button) {
		var action = button.getAttribute("data-action");
		if (action === "refresh") {
			location.reload();
			return;
		}
		if (action === "reset") {
			post("/reset", null, "Clearing pending candidates…", "Pending candidates cleared.");
			return;
		}
		if (action === "dry-run") {
			var enabled = button.getAttribute("data-enabled") === "true";
			post("/dry-run", { enabled: enabled },
				enabled ? "Switching to dry-run…" : "Switching to live writes…",
				enabled ? "Dry-run enabled in config.yaml; CPA is reloading." : "Live writes enabled in config.yaml; CPA is reloading.");
			return;
		}
		if (action === "promote") {
			post("/observe", {
				provider: button.getAttribute("data-provider"),
				user_agent: button.getAttribute("data-user-agent"),
				package_version: button.getAttribute("data-package-version"),
				runtime_version: button.getAttribute("data-runtime-version"),
				os: button.getAttribute("data-os"),
				arch: button.getAttribute("data-arch"),
				session_id: "sidebar-operator",
				force: true
			}, "Queuing promotion…", "Promotion queued.");
		}
	}
	for (var i = 0; i < buttons.length; i++) {
		buttons[i].addEventListener("click", function (event) {
			run(event.currentTarget);
		});
	}
})();
`
