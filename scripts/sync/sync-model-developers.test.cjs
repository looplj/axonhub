const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const scriptPath = path.join(__dirname, "sync-model-developers.js");
const source = fs.readFileSync(scriptPath, "utf8");
const start = source.indexOf("function syncThinkingMachinesModels(");
const end = source.indexOf("\nfunction mergeWithModelsJson(", start);
const context = {
	fs,
	THINKING_MACHINES_MODEL_IDS: [
		"thinkingmachines/Inkling-2-Mini",
		"thinkingmachines/Inkling-2-Small",
	],
	deepClone: (value) => JSON.parse(JSON.stringify(value)),
};
vm.createContext(context);
vm.runInContext(`${source.slice(start, end)}; this.convert = syncThinkingMachinesModels;`, context);

function fixture() {
	const directory = fs.mkdtempSync(path.join(os.tmpdir(), "sync-models-test-"));
	const modelsPath = path.join(directory, "models.json");
	const models = {
		thinkingmachines: {
			models: [
				{ id: "thinkingmachines/inkling-2-mini", release_date: "2026-11-20" },
				{ id: "thinkingmachines/inkling-2-small", release_date: "2026-11-05" },
			],
		},
	};
	fs.writeFileSync(modelsPath, `${JSON.stringify(models, null, 2)}\n`);
	return { directory, modelsPath, models };
}

function modelsDev(overrides = {}) {
	return {
		thinkingmachines: {
			models: {
				"thinkingmachines/Inkling-2-Mini": {
					name: "Inkling 2 Mini",
					canonical_model_id: "thinkingmachines/inkling-2-mini",
					...overrides.mini,
				},
				"thinkingmachines/Inkling-2-Small": {
					name: "Inkling 2 Small",
					canonical_model_id: "thinkingmachines/inkling-2-small",
					...overrides.small,
				},
			},
		},
	};
}

test("syncThinkingMachinesModels converts records without writing the source", (t) => {
	const { directory, modelsPath } = fixture();
	t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
	const before = fs.readFileSync(modelsPath, "utf8");

	const converted = context.convert(modelsPath, modelsDev());

	assert.equal(fs.readFileSync(modelsPath, "utf8"), before);
	assert.equal(
		JSON.stringify(converted.thinkingmachines.models.map((model) => model.id)),
		JSON.stringify([
			"thinkingmachines/inkling-2-mini",
			"thinkingmachines/inkling-2-small",
		]),
	);
	assert.equal(converted.thinkingmachines.models[0].display_name, "Inkling 2 Mini");
	assert.equal(
		JSON.stringify(converted.thinkingmachines.models[0].reasoning),
		JSON.stringify({ supported: true, default: true }),
	);
});

for (const canonicalModelID of [undefined, "", "   "]) {
	test(`syncThinkingMachinesModels rejects missing canonical ID ${JSON.stringify(canonicalModelID)} without writing`, (t) => {
		const { directory, modelsPath } = fixture();
		t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
		const before = fs.readFileSync(modelsPath, "utf8");

		assert.throws(
			() => context.convert(modelsPath, modelsDev({ mini: { canonical_model_id: canonicalModelID } })),
			/canonical_model_id/,
		);
		assert.equal(fs.readFileSync(modelsPath, "utf8"), before);
	});
}

test("syncThinkingMachinesModels rejects a missing source record without writing", (t) => {
	const { directory, modelsPath } = fixture();
	t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
	const before = fs.readFileSync(modelsPath, "utf8");
	const data = modelsDev();
	delete data.thinkingmachines.models["thinkingmachines/Inkling-2-Small"];

	assert.throws(
		() => context.convert(modelsPath, data),
		/thinkingmachines\/Inkling-2-Small/,
	);
	assert.equal(fs.readFileSync(modelsPath, "utf8"), before);
});
