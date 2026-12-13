// 职责: 验证 Interactions 请求的会话预览保留文本、工具及多模态内容。
// 关联文件:
//   frontend/src/features/requests/utils/request-conversation.ts
import assert from 'node:assert/strict';
import test from 'node:test';
import { parseRequestConversation } from './request-conversation.ts';

test('previews stateless Interactions text and system instructions', () => {
  const conversation = parseRequestConversation({ model: '3.8-flash', system_instruction: 'Be concise', input: 'Hello', store: false }, 'gemini/interactions');
  assert.deepEqual(conversation.messages.map(({ role, content }) => ({ role, content })), [
    { role: 'system', content: 'Be concise' }, { role: 'user', content: 'Hello' },
  ]);
});

test('preserves modern Interactions steps, multimodal parts and tool results', () => {
  const image = { type: 'image', uri: 'https://example.com/image.png' };
  const conversation = parseRequestConversation({
    input: [
      { type: 'user_input', content: [{ type: 'text', text: 'Describe' }, image] },
      { type: 'function_call', id: 'call-1', name: 'lookup', arguments: { q: 'image' } },
      { type: 'function_result', call_id: 'call-1', result: 'Found' },
      { type: 'thought', summary: [{ type: 'text', text: 'Checking the result' }] },
      { type: 'model_output', content: [{ type: 'text', text: 'Done' }] },
    ],
    tools: [{ type: 'function', name: 'lookup', parameters: { type: 'object' } }],
  }, 'gemini/interactions');
  assert.equal(conversation.messages[0].content, 'Describe');
  assert.deepEqual(conversation.messages[0].contentParts[1], image);
  assert.equal(conversation.messages[1].role, 'assistant');
  assert.equal(conversation.messages[1].toolCalls[0].name, 'lookup');
  assert.equal(conversation.messages[2].role, 'tool');
  assert.equal(conversation.messages[2].toolCallId, 'call-1');
  assert.equal(conversation.messages[2].content, 'Found');
  assert.equal(conversation.messages[3].role, 'assistant');
  assert.equal(conversation.messages[3].reasoning, 'Checking the result');
  assert.equal(conversation.messages[4].content, 'Done');
  assert.equal(conversation.tools[0].name, 'lookup');
});
