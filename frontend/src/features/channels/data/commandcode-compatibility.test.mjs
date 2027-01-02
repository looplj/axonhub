// Purpose: Verify pure-function rules for Claude Code compatibility candidates and selected values (exact deduplication, case preservation, historical value retention).
// Related files:
//   frontend/src/features/channels/data/commandcode-compatibility.ts
//   frontend/src/features/channels/data/channel-model-aliases.ts
// Applicable rules:
//   .agents/rules/frontend-general.md
import assert from 'node:assert/strict';
import test from 'node:test';
import {
  addCompatibilityModel,
  buildCompatibilityModelSelection,
  filterCompatibilityCandidates,
  toggleCompatibilityModel,
} from './commandcode-compatibility.ts';

test('同一实际 ID 在 supportedModels 中重复出现时，候选只保留一个', () => {
  const selection = buildCompatibilityModelSelection({
    supportedModels: ['deepseek/deepseek-v4.1-flash', 'deepseek/deepseek-v4.1-flash'],
    selectedModels: ['deepseek/deepseek-v4.1-flash'],
  });
  assert.deepEqual(selection.candidates, ['deepseek/deepseek-v4.1-flash']);
  assert.deepEqual(selection.selected, ['deepseek/deepseek-v4.1-flash']);
  assert.deepEqual(selection.staleSelected, []);
});

test('候选与已选按精确 ID 去重，保留首次大小写并忽略空值', () => {
  const selection = buildCompatibilityModelSelection({
    supportedModels: ['Vendor/GPT', 'vendor/gpt', 'Vendor/GPT', ''],
    selectedModels: ['Vendor/GPT', '', 'Vendor/GPT'],
  });
  assert.deepEqual(selection.candidates, ['Vendor/GPT', 'vendor/gpt']);
  assert.deepEqual(selection.selected, ['Vendor/GPT']);
  assert.deepEqual(selection.staleSelected, []);
});

test('实际 ID 大小写与前缀原样保留，搜索忽略大小写但不改写保存值', () => {
  const selection = buildCompatibilityModelSelection({ supportedModels: ['Vendor/GPT'], selectedModels: [] });
  assert.deepEqual(selection.candidates, ['Vendor/GPT']);
  assert.deepEqual(filterCompatibilityCandidates(selection.candidates, ' vendor/gpt '), ['Vendor/GPT']);
  const next = addCompatibilityModel(selection.selected, selection.candidates[0]);
  assert.deepEqual(next, ['Vendor/GPT']);
});

test('被 hideOriginalModels 隐藏的直通条目仍是当前列表中的上游候选', () => {
  const selection = buildCompatibilityModelSelection({
    supportedModels: ['hidden-direct-model'],
    selectedModels: ['hidden-direct-model'],
  });
  assert.deepEqual(selection.candidates, ['hidden-direct-model']);
  assert.deepEqual(selection.staleSelected, []);
});

test('已选历史值完整保留并标记，不自动替换为映射目标', () => {
  const selection = buildCompatibilityModelSelection({
    supportedModels: ['new-provider/model'],
    selectedModels: ['old-provider/model'],
  });
  assert.deepEqual(selection.candidates, ['new-provider/model']);
  assert.deepEqual(selection.selected, ['old-provider/model']);
  assert.deepEqual(selection.staleSelected, ['old-provider/model']);
});

test('候选为空但已有选择时仍可管理，计数按真实选择计算', () => {
  const selection = buildCompatibilityModelSelection({ supportedModels: [], selectedModels: ['old-provider/model'] });
  assert.deepEqual(selection.candidates, []);
  assert.equal(selection.selected.length, 1);
  assert.deepEqual(selection.staleSelected, ['old-provider/model']);
  assert.deepEqual(toggleCompatibilityModel(selection.selected, 'old-provider/model'), []);
});

test('已移除的模型不会借旧预览复活，候选随当前列表更新且去重', () => {
  const before = buildCompatibilityModelSelection({
    supportedModels: ['removed-model', 'kept-model', 'kept-model'],
    selectedModels: ['removed-model'],
  });
  assert.deepEqual(before.candidates, ['removed-model', 'kept-model']);
  const after = buildCompatibilityModelSelection({ supportedModels: ['kept-model'], selectedModels: ['removed-model'] });
  assert.deepEqual(after.candidates, ['kept-model']);
  assert.deepEqual(after.staleSelected, ['removed-model']);
});

test('重复选中幂等，未知项取消后不作为新候选出现', () => {
  assert.deepEqual(addCompatibilityModel(['a'], 'a'), ['a']);
  assert.deepEqual(addCompatibilityModel(['old-provider/model'], 'old-provider/model'), ['old-provider/model']);
  assert.deepEqual(toggleCompatibilityModel(['a', 'b'], 'b'), ['a']);
  assert.deepEqual(toggleCompatibilityModel(['a'], ''), ['a']);
});

test('空对象、null 与缺失字段按默认值处理', () => {
  assert.deepEqual(buildCompatibilityModelSelection({ supportedModels: [], selectedModels: undefined }), {
    candidates: [],
    selected: [],
    staleSelected: [],
  });
  assert.deepEqual(buildCompatibilityModelSelection({ supportedModels: ['m'], selectedModels: null }).selected, []);
});
