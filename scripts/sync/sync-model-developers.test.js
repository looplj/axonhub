// 职责: 验证直接 HTTPS 和 CONNECT 代理响应在多字节 UTF-8 字符分片时解析正确。
// 关联文件:
//   scripts/sync/sync-model-developers.js
const assert = require("node:assert/strict");
const { EventEmitter } = require("node:events");
const http = require("node:http");
const https = require("node:https");
const test = require("node:test");

const { fetchJSON } = require("./sync-model-developers.js");

const payload = { name: "Amazon Ergo-1.0 中文" };
const responseBuffer = Buffer.from(JSON.stringify(payload), "utf8");
const characterStart = responseBuffer.indexOf(Buffer.from("中", "utf8"));
assert.ok(characterStart >= 0, "test payload must contain the split character");
const splitPoint = characterStart + 1;
const responseChunks = [
	responseBuffer.subarray(0, splitPoint),
	responseBuffer.subarray(splitPoint),
];

const proxyVariables = [
	"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy",
];

function clearProxyEnvironment() {
	const previous = Object.fromEntries(
		proxyVariables.map((name) => [name, process.env[name]]),
	);
	for (const name of proxyVariables) delete process.env[name];
	return previous;
}

function restoreProxyEnvironment(previous) {
	for (const name of proxyVariables) {
		if (previous[name] === undefined) delete process.env[name];
		else process.env[name] = previous[name];
	}
}

function emitResponse(callback) {
	const response = new EventEmitter();
	callback(response);
	for (const chunk of responseChunks) response.emit("data", chunk);
	response.emit("end");
}

test("direct HTTPS fetchJSON preserves UTF-8 split across chunks", async (t) => {
	const previousProxy = clearProxyEnvironment();
	t.after(() => restoreProxyEnvironment(previousProxy));

	t.mock.method(https, "get", (_url, callback) => {
		const request = new EventEmitter();
		process.nextTick(() => emitResponse(callback));
		return request;
	});

	assert.deepEqual(
		await fetchJSON("https://example.test/catalog"),
		payload,
	);
});

test("CONNECT proxy fetchJSON preserves UTF-8 split across chunks", async (t) => {
	const previousProxy = clearProxyEnvironment();
	process.env.HTTPS_PROXY = "http://proxy.test:8080";
	t.after(() => restoreProxyEnvironment(previousProxy));

	const connectRequest = new EventEmitter();
	connectRequest.end = () => {
		process.nextTick(() => {
			connectRequest.emit("connect", { statusCode: 200 }, new EventEmitter());
		});
	};
	t.mock.method(http, "request", (options) => {
		assert.equal(options.method, "CONNECT");
		return connectRequest;
	});

	t.mock.method(https, "request", (options, callback) => {
		assert.equal(options.hostname, "example.test");
		const request = new EventEmitter();
		request.end = () => process.nextTick(() => emitResponse(callback));
		return request;
	});

	assert.deepEqual(
		await fetchJSON("https://example.test/catalog"),
		payload,
	);
});
