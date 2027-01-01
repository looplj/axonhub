#!/usr/bin/env node

const https = require("node:https");
const http = require("node:http");
const fs = require("node:fs");
const path = require("node:path");
const { URL } = require("node:url");

const SOURCE_URL =
	"https://raw.githubusercontent.com/ThinkInAIXYZ/PublicProviderConf/refs/heads/dev/dist/all.json";
const CONSTANTS_PATH = path.join(
	__dirname,
	"../../frontend/src/features/models/data/constants.ts",
);
const OUTPUT_PATH = path.join(
	__dirname,
	"../../frontend/src/features/models/data/providers.json",
);
const MODELS_JSON_PATH = path.join(__dirname, "./models.json");

const KWAIPILOT_DEVELOPER_ID = "kwaipilot";
const MODELS_DEV_URL = "https://models.dev/api.json?type=all";
const THINKING_MACHINES_MODEL_IDS = [
	"thinkingmachines/Inkling-2-Mini",
	"thinkingmachines/Inkling-2-Small",
];

function deepClone(value) {
	return JSON.parse(JSON.stringify(value));
}

function getMetadataItemKey(value) {
	if (value === null) {
		return "null";
	}

	if (Array.isArray(value)) {
		return `array:${JSON.stringify(value)}`;
	}

	if (typeof value === "object") {
		return `object:${JSON.stringify(value)}`;
	}

	return `${typeof value}:${String(value)}`;
}

function isObject(value) {
	return value != null && typeof value === "object" && !Array.isArray(value);
}

function mergeDefined(target, source) {
	if (!isObject(target) || !isObject(source)) {
		return target;
	}

	for (const [key, value] of Object.entries(source)) {
		if (value == null) {
			continue;
		}

		if (Array.isArray(value)) {
			if (!Array.isArray(target[key])) {
				target[key] = deepClone(value);
				continue;
			}

			const merged = [...target[key]];
			const existingKeys = new Set(
				(target[key] || []).map((item) => getMetadataItemKey(item)),
			);

			for (const item of value) {
				const key = getMetadataItemKey(item);
				if (existingKeys.has(key)) {
					continue;
				}

				existingKeys.add(key);
				merged.push(item);
			}

			target[key] = merged;
			continue;
		}

		if (isObject(value)) {
			if (!isObject(target[key])) {
				target[key] = {};
			}
			mergeDefined(target[key], value);
			continue;
		}

		if (target[key] == null || target[key] === "") {
			target[key] = value;
		}
	}

	return target;
}

function normalizeKATSuffix(modelId) {
	if (typeof modelId !== "string") {
		return "";
	}

	const trimmed = modelId.trim();
	if (!trimmed) {
		return "";
	}

	const slashIndex = trimmed.indexOf("/");
	const rawSuffix = slashIndex >= 0 ? trimmed.slice(slashIndex + 1) : trimmed;
	return rawSuffix.trim().toLowerCase();
}

function normalizeKATModelID(modelId) {
	const suffix = normalizeKATSuffix(modelId);
	return suffix;
}

function isKATFamilyModel(model) {
	const modelId = typeof model?.id === "string" ? model.id : "";
	const family = typeof model?.family === "string" ? model.family : "";
	const normalizedFamily = family.toLowerCase();

	return (
		normalizedFamily === "kat-coder" ||
		/^kwaipilot\//i.test(modelId) ||
		/^kuaishou\//i.test(modelId) ||
		/(^|\/)(kat-coder|kat-dev)/i.test(modelId)
	);
}

function buildKWAIPilotProvider(data) {
	const modelsByID = new Map();

	for (const provider of Object.values(data.providers || {})) {
		const models = Array.isArray(provider?.models) ? provider.models : [];
		for (const model of models) {
			if (!isKATFamilyModel(model)) {
				continue;
			}

			const normalizedID = normalizeKATModelID(model.id);
			if (!normalizedID) {
				continue;
			}

			const normalizedModel = deepClone(model);
			normalizedModel.id = normalizedID;
			normalizedModel.family = normalizedModel.family || "kat-coder";

			const existing = modelsByID.get(normalizedID);
			if (existing) {
				mergeDefined(existing, normalizedModel);
			} else {
				modelsByID.set(normalizedID, normalizedModel);
			}
		}
	}

	if (modelsByID.size === 0) {
		return null;
	}

	return {
		id: KWAIPILOT_DEVELOPER_ID,
		name: "KwaiPilot",
		display_name: "KwaiPilot",
		models: Array.from(modelsByID.values()),
	};
}

function fetchJSON(url) {
	return new Promise((resolve, reject) => {
		const proxyUrl =
			process.env.HTTPS_PROXY ||
			process.env.https_proxy ||
			process.env.HTTP_PROXY ||
			process.env.http_proxy;

		if (!proxyUrl) {
			https
				.get(url, (res) => {
					const chunks = [];

					res.on("data", (chunk) => {
						chunks.push(chunk);
					});

					res.on("end", () => {
						try {
							resolve(JSON.parse(Buffer.concat(chunks).toString("utf8")));
						} catch (e) {
							reject(new Error(`Failed to parse JSON: ${e.message}`));
						}
					});
				})
				.on("error", reject);
			return;
		}

		console.log("Using proxy:", proxyUrl);
		const targetUrl = new URL(url);
		const proxy = new URL(proxyUrl);

		const connectOptions = {
			method: "CONNECT",
			host: proxy.hostname,
			port: proxy.port || 80,
			path: `${targetUrl.hostname}:443`,
			headers: { Host: targetUrl.hostname },
		};

		if (proxy.username || proxy.password) {
			const auth = Buffer.from(`${proxy.username}:${proxy.password}`).toString(
				"base64",
			);
			connectOptions.headers["Proxy-Authorization"] = `Basic ${auth}`;
		}

		const connectReq = http.request(connectOptions);

		connectReq.on("connect", (res, socket) => {
			if (res.statusCode !== 200) {
				reject(new Error(`Proxy CONNECT failed: ${res.statusCode}`));
				return;
			}

			const tlsOptions = {
				socket,
				hostname: targetUrl.hostname,
				path: targetUrl.pathname + targetUrl.search,
				method: "GET",
			};

			const tlsReq = https.request(tlsOptions, (tlsRes) => {
				const chunks = [];
				tlsRes.on("data", (chunk) => {
					chunks.push(chunk);
				});
				tlsRes.on("end", () => {
					try {
						resolve(JSON.parse(Buffer.concat(chunks).toString("utf8")));
					} catch (e) {
						reject(new Error(`Failed to parse JSON: ${e.message}`));
					}
				});
			});

			tlsReq.on("error", reject);
			tlsReq.end();
		});

		connectReq.on("error", reject);
		connectReq.end();
	});
}

module.exports = { fetchJSON };

function extractDeveloperIds(constantsPath) {
	const content = fs.readFileSync(constantsPath, "utf8");
	const match = content.match(/export const DEVELOPER_IDS = \[([\s\S]*?)\]/);

	if (!match) {
		throw new Error("Could not find DEVELOPER_IDS in constants.ts");
	}

	const idsString = match[1];
	const ids = idsString
		.split(",")
		.map((line) => line.trim())
		.filter((line) => line.startsWith("'") || line.startsWith('"'))
		.map((line) => line.replace(/^['"]|['"]$/g, ""));

	return ids;
}

function filterProviders(data, allowedIds) {
	if (!data.providers) {
		throw new Error("Invalid data structure: missing providers field");
	}

	const filtered = {};

	for (const [key, value] of Object.entries(data.providers)) {
		if (allowedIds.includes(value.id)) {
			filtered[key] = value;
		}
	}

	// Build meta developer from upstream meta provider (Meta Model API,
	// carries the Muse lineup) plus llama channel's llama models
	if (allowedIds.includes("meta")) {
		const metaModels = new Map();
		const upstreamMeta = data.providers.meta || null;

		if (upstreamMeta) {
			for (const model of upstreamMeta.models || []) {
				metaModels.set(model.id, deepClone(model));
			}
		}

		if (data.providers.llama) {
			for (const model of data.providers.llama.models || []) {
				if (!model.id?.toLowerCase().startsWith("llama")) continue;
				if (!metaModels.has(model.id)) {
					metaModels.set(model.id, deepClone(model));
				}
			}
		}

		if (metaModels.size > 0) {
			filtered.meta = {
				...(upstreamMeta || data.providers.llama || {}),
				id: "meta",
				name: "Meta",
				display_name: "Meta",
				models: Array.from(metaModels.values()),
			};
			console.log(
				`Merged ${metaModels.size} models (muse + llama) into meta developer`,
			);
		}
	}

	// Aggregate IBM Granite models from all providers
	if (allowedIds.includes("ibm")) {
		const graniteModels = [];
		const seen = new Set();

		for (const provider of Object.values(data.providers)) {
			for (const model of provider.models || []) {
				const id = model.id?.toLowerCase() || "";
				if (seen.has(id)) continue;
				if (!id.includes("granite") && !id.includes("ibm")) continue;

				// Skip embedding models
				if (id.includes("embedding")) continue;
				// Skip guardian/guardrail models
				if (id.includes("guardian")) continue;
				// Skip Cloudflare-hosted duplicates (@cf/ or workers-ai/ prefixes)
				if (id.startsWith("@cf/") || id.includes("workers-ai/")) continue;

				seen.add(id);
				graniteModels.push(model);
			}
		}

		if (graniteModels.length > 0) {
			filtered.ibm = {
				id: "ibm",
				name: "IBM",
				display_name: "IBM",
				models: graniteModels,
			};
			console.log(
				`Aggregated ${graniteModels.length} Granite models to ibm developer`,
			);
		}
	}

	// Map doubao channel's doubao models to bytedance developer
	if (allowedIds.includes("bytedance") && data.providers.doubao) {
		const doubaoProvider = data.providers.doubao;
		const doubaoModels = (doubaoProvider.models || []).filter((m) =>
			m.id?.toLowerCase().startsWith("doubao"),
		);
		if (doubaoModels.length > 0) {
			filtered.bytedance = {
				...doubaoProvider,
				id: "bytedance",
				name: "ByteDance",
				display_name: "ByteDance",
				models: doubaoModels,
			};
			console.log(
				`Mapped ${doubaoModels.length} doubao models to bytedance developer`,
			);
		}
	}

	// Merge Tencent plan providers into the Tencent developer
	if (allowedIds.includes("tencent")) {
		const tencentProviderKeys = [
			"tencent-token-plan",
			"tencent-tokenhub",
			"tencent-coding-plan",
		];
		const mergedModels = new Map();
		const baseProvider = filtered.tencent || data.providers.tencent || null;

		// Process the base provider first so its metadata takes precedence
		if (baseProvider) {
			for (const model of baseProvider.models || []) {
				const id = model.id?.toLowerCase() || "";
				const normalizedId = id.startsWith("tencent/")
					? id.slice("tencent/".length)
					: id;
				if (normalizedId && !mergedModels.has(normalizedId)) {
					mergedModels.set(normalizedId, deepClone(model));
				}
			}
		}

		for (const key of tencentProviderKeys) {
			const provider = data.providers[key];
			if (!provider) continue;

			for (const model of provider.models || []) {
				const id = model.id?.toLowerCase() || "";
				const normalizedId = id.startsWith("tencent/")
					? id.slice("tencent/".length)
					: id;
				const isTencentModel =
					normalizedId === "hy3" ||
					normalizedId === "hy4" ||
					normalizedId.startsWith("hy3-") ||
					normalizedId.startsWith("hy4-") ||
					normalizedId.startsWith("hunyuan-");

				if (!isTencentModel || mergedModels.has(normalizedId)) continue;
				mergedModels.set(normalizedId, deepClone(model));
			}
		}

		if (mergedModels.size > 0) {
			filtered.tencent = {
				...(baseProvider || {}),
				id: "tencent",
				name: "Tencent",
				display_name: "Tencent",
				models: Array.from(mergedModels.values()),
			};
			console.log(
				`Merged ${mergedModels.size} Hy3/Hy4/Hunyuan models into Tencent developer`,
			);
		}
	}

	// Merge xiaomi-token-plan-* providers into xiaomi developer
	if (allowedIds.includes("xiaomi")) {
		const xiaomiTokenPlanKeys = [
			"xiaomi-token-plan-cn",
			"xiaomi-token-plan-sgp",
			"xiaomi-token-plan-ams",
		];
		const mergedModels = new Map();
		const baseProvider = filtered.xiaomi || data.providers.xiaomi || null;

		// Process base provider first so its real pricing takes precedence
		if (baseProvider) {
			for (const model of baseProvider.models || []) {
				mergedModels.set(model.id, deepClone(model));
			}
		}

		// Add token-plan models only for IDs not already present
		for (const key of xiaomiTokenPlanKeys) {
			const provider = data.providers[key];
			if (!provider) continue;
			for (const model of provider.models || []) {
				if (!mergedModels.has(model.id)) {
					mergedModels.set(model.id, deepClone(model));
				}
			}
		}

		if (mergedModels.size > 0) {
			filtered.xiaomi = {
				...(baseProvider || {}),
				id: "xiaomi",
				name: "Xiaomi",
				display_name: "Xiaomi",
				models: Array.from(mergedModels.values()),
			};
			console.log(
				`Merged ${mergedModels.size} models from xiaomi-token-plan-* into xiaomi developer`,
			);
		}
	}

	if (allowedIds.includes(KWAIPILOT_DEVELOPER_ID)) {
		const kwaipilotProvider = buildKWAIPilotProvider(data);
		if (kwaipilotProvider) {
			filtered[KWAIPILOT_DEVELOPER_ID] = kwaipilotProvider;
			console.log(
				`Mapped ${kwaipilotProvider.models.length} KAT-family models to ${KWAIPILOT_DEVELOPER_ID} developer`,
			);
		}
	}

	if (allowedIds.includes("nvidia") && filtered.nvidia) {
		const nvidiaProvider = filtered.nvidia;
		const nvidiaModels = (nvidiaProvider.models || []).filter((m) =>
			m.id?.toLowerCase().startsWith("nvidia/"),
		);
		if (nvidiaModels.length > 0) {
			filtered.nvidia = {
				...nvidiaProvider,
				models: nvidiaModels,
			};
			console.log(
				`Filtered ${nvidiaModels.length} NVIDIA-created models from ${nvidiaProvider.models.length} total`,
			);
		}
	}

	// thinkingmachines canonical models are curated in scripts/sync/models.json
	// (models.dev lab page); the upstream entry only carries tinker-specific
	// model IDs, so exclude it and let mergeWithModelsJson supply it.
	if (allowedIds.includes("thinkingmachines")) {
		delete filtered.thinkingmachines;
		console.log(
			"Excluded upstream thinkingmachines provider entry (canonical models come from models.json)",
		);
	}

	return { providers: filtered };
}

function sortModelsByDate(data) {
	for (const provider of Object.values(data.providers)) {
		if (provider.models && Array.isArray(provider.models)) {
			provider.models.sort((a, b) => {
				const dateA = a.release_date ? new Date(a.release_date) : new Date(0);
				const dateB = b.release_date ? new Date(b.release_date) : new Date(0);
				return dateB - dateA;
			});
		}
	}
	return data;
}

// Upstream (models.dev via PublicProviderConf) reshuffles provider keys every few
// weeks, which turns a one-line data change into a whole-file git diff. Sorting keys
// keeps unchanged data byte-identical, so sync PRs only show real changes.
function sortObjectKeys(value) {
	if (Array.isArray(value)) {
		return value.map(sortObjectKeys);
	}

	if (isObject(value)) {
		// null prototype: a source "__proto__" key must survive as an own property
		const sorted = Object.create(null);
		for (const key of Object.keys(value).sort()) {
			sorted[key] = sortObjectKeys(value[key]);
		}
		return sorted;
	}

	return value;
}

function syncThinkingMachinesModels(modelsJsonPath, modelsDevData) {
	const selected = THINKING_MACHINES_MODEL_IDS.map((modelID) => {
		const model = modelsDevData?.thinkingmachines?.models?.[modelID];
		if (!model) {
			throw new Error(`Models.dev is missing required model: ${modelID}`);
		}
		if (
			typeof model.canonical_model_id !== "string" ||
			!model.canonical_model_id.trim()
		) {
			throw new Error(`Models.dev model ${modelID} has no canonical_model_id`);
		}

		return {
			...deepClone(model),
			id: model.canonical_model_id,
			canonical_model_id: model.canonical_model_id,
			display_name: model.name,
			reasoning: { supported: true, default: true },
			type: "chat",
		};
	});

	const modelsJson = JSON.parse(fs.readFileSync(modelsJsonPath, "utf8"));
	const provider = modelsJson.thinkingmachines;
	if (!provider || !Array.isArray(provider.models)) {
		throw new Error("models.json is missing thinkingmachines.models");
	}

	for (const model of selected) {
		const index = provider.models.findIndex(
			(existing) => existing.id === model.id,
		);
		if (index >= 0) {
			provider.models[index] = model;
		} else {
			provider.models.push(model);
		}
	}

	return modelsJson;
}

function mergeWithModelsJson(data, modelsJsonPath, updatedModelsJson) {
	if (!fs.existsSync(modelsJsonPath)) {
		console.log("models.json does not exist, skipping merge");
		return data;
	}

	console.log("Merging with models.json...");
	const modelsJson =
		updatedModelsJson || JSON.parse(fs.readFileSync(modelsJsonPath, "utf8"));

	for (const [providerKey, models] of Object.entries(modelsJson)) {
		if (data.providers[providerKey]) {
			if (!Array.isArray(models)) continue;
			const existingProvider = data.providers[providerKey];
			if (!existingProvider.models) {
				existingProvider.models = [];
			}

			const existingIds = new Set(existingProvider.models.map((m) => m.id));

			for (const model of models) {
				if (!existingIds.has(model.id)) {
					existingProvider.models.push(model);
					existingIds.add(model.id);
				}
			}
		} else if (Array.isArray(models)) {
			data.providers[providerKey] = {
				id: providerKey,
				models: models,
			};
		} else if (isObject(models) && Array.isArray(models.models)) {
			data.providers[providerKey] = {
				...models,
				id: models.id || providerKey,
				models: models.models,
			};
		}
	}

	return data;
}

async function main() {
	try {
		console.log("Fetching model developers data from:", SOURCE_URL);
		const data = await fetchJSON(SOURCE_URL);
		console.log("Fetching curated Thinking Machines models from:", MODELS_DEV_URL);
		const modelsDevData = await fetchJSON(MODELS_DEV_URL);

		console.log("Extracting allowed developer IDs from:", CONSTANTS_PATH);
		const allowedIds = extractDeveloperIds(CONSTANTS_PATH);
		console.log("Allowed developer IDs:", allowedIds);

		console.log("Filtering providers...");
		const filtered = filterProviders(data, allowedIds);

		const providerCount = Object.keys(filtered.providers).length;
		console.log(`Filtered to ${providerCount} providers`);

		console.log("Merging with models.json...");
		const updatedModelsJson = syncThinkingMachinesModels(
			MODELS_JSON_PATH,
			modelsDevData,
		);
		mergeWithModelsJson(filtered, MODELS_JSON_PATH, updatedModelsJson);

		console.log("Sorting models by release date...");
		sortModelsByDate(filtered);

		console.log("Sorting object keys...");
		const stable = sortObjectKeys(filtered);

		const serialized = `${JSON.stringify(stable, null, 2)}\n`;
		console.log("Writing to:", OUTPUT_PATH);
		fs.writeFileSync(OUTPUT_PATH, serialized);

		const backendFallbackPath = path.join(
			__dirname,
			"../../internal/server/biz/catalogdata/providers.json",
		);
		fs.mkdirSync(path.dirname(backendFallbackPath), { recursive: true });
		console.log("Writing backend fallback to:", backendFallbackPath);
		fs.writeFileSync(backendFallbackPath, serialized);

		const backendModelsPath = path.join(
			__dirname,
			"../../internal/server/biz/catalogdata/models.json",
		);
		fs.writeFileSync(
			MODELS_JSON_PATH,
			`${JSON.stringify(updatedModelsJson, null, 2)}\n`,
		);
		fs.copyFileSync(MODELS_JSON_PATH, backendModelsPath);

		console.log("Sync completed successfully!");
	} catch (error) {
		console.error("Error during sync:", error.message);
		process.exit(1);
	}
}

if (require.main === module) {
	main();
}
