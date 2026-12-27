"use strict";

// Execute the shipped scripts with a synthetic DOM and an in-memory fetch.
// No network, real storage or management endpoint is available in the VM.
const assert = require("node:assert/strict");
const vm = require("node:vm");
const scripts = JSON.parse(require("node:fs").readFileSync(0, "utf8"));
const settle = () => new Promise(resolve => setImmediate(resolve));

function page({key, status, body}) {
	const calls = [];
	const note = {};
	const result = {};
	const proxy = {hidden: true};
	const promote = {
		getAttribute: name => ({
			"data-action": "promote", "data-provider": "codex", "data-user-agent": "codex-tui/0.160.1",
		})[name],
	};
	for (const button of [proxy, promote]) {
		button.addEventListener = (event, fn) => {
			assert.equal(event, "click");
			button.click = () => fn({currentTarget: button});
		};
	}
	const auth = {
		managementPath: suffix => "/prefix/management" + suffix,
		authHeaders: extra => key ? {...extra, Authorization: "Bearer fixture"} : {...extra},
	};
	const state = {result, note, calls, proxy, promote, reloads: 0};
	const fetch = async (url, init) => {
		calls.push({url, init});
		return {
			ok: status >= 200 && status < 300, status,
			headers: {get: () => "text/html"},
			text: async () => "<html>authenticated</html>",
			json: async () => body,
		};
	};
	const location = {search: "?test=1", reload: () => state.reloads++};
	const document = {
		getElementById: id => ({"session-note": note, "proxy-session": proxy, "action-result": result})[id],
		querySelectorAll: () => [promote],
		open() {}, write(html) {state.html = html;}, close() {},
	};
	state.run = source => vm.runInNewContext(source, {
		window: {autoBaselineAuth: auth, fetch, location}, document, location, fetch,
		setTimeout: fn => fn(),
	});
	return state;
}

async function testResource() {
	const plain = page({key: false, status: 200});
	plain.run(scripts.resource);
	await settle();
	assert.equal(plain.calls.length, 0, "public page attempted management without a key");
	assert.match(plain.note.textContent, /proxy/i);
	assert.equal(plain.proxy.hidden, false);
	plain.proxy.click();
	await settle();
	assert.equal(plain.calls.length, 1);
	assert.equal(plain.calls[0].init.credentials, "same-origin");
	assert.equal(plain.calls[0].init.headers.Authorization, undefined);
	assert.equal(plain.html, "<html>authenticated</html>");
	for (const status of [200, 401, 403]) {
		const remembered = page({key: true, status});
		remembered.run(scripts.resource);
		await settle();
		assert.equal(remembered.calls.length, 1);
		const {url, init} = remembered.calls[0];
		assert.equal(url, "/prefix/management/status/html?test=1");
		assert.equal(init.headers.Authorization, "Bearer fixture");
		assert.equal(init.credentials, "same-origin");
		if (status === 200) assert.equal(remembered.html, "<html>authenticated</html>");
		else {
			assert.equal(remembered.html, undefined);
			assert.match(remembered.note.textContent, /redacted/i);
		}
	}
}

async function testPromotion() {
	for (const body of [
		{accepted:true, reason:"force ignored: paused"},
		{accepted:true, reason:"force ignored: another candidate with the same or a higher version is queued"},
		{accepted:true, queued:false},
		{accepted:true, queued:true},
	]) {
		const p = page({key: true, status: 202, body});
		p.run(scripts.actions);
		p.promote.click();
		await settle();
		assert.equal(p.calls.length, 1);
		const {url, init} = p.calls[0];
		assert.equal(url, "/prefix/management/observe?test=1");
		assert.equal(init.method, "POST");
		assert.equal(init.headers["X-Auto-Baseline-Action"], "1");
		assert.equal(init.headers.Authorization, "Bearer fixture");
		assert.equal(JSON.parse(init.body).force, true);
		if (body.queued) {
			assert.match(p.result.textContent, /Promotion queued/);
			assert.equal(p.reloads, 1);
		} else {
			assert.doesNotMatch(p.result.textContent, /Promotion queued/);
			if (body.reason) assert.ok(p.result.textContent.includes(body.reason));
			assert.equal(p.promote.disabled, false);
			assert.equal(p.reloads, 0);
		}
	}
}

(process.argv[2] === "resource" ? testResource : testPromotion)().catch(error => {
	console.error(error);
	process.exitCode = 1;
});
