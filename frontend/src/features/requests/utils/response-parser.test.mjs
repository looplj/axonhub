import assert from 'node:assert/strict';
import test from 'node:test';
import { parseResponse } from './response-parser.ts';

test('keeps interleaved legacy completion choices separate in the response preview', () => {
  const chunks = [
    { data: { choices: [{ index: 1, text: 'good' }, { index: 0, text: 'hel' }] } },
    { data: { choices: [{ index: 0, text: 'lo', finish_reason: 'stop' }] } },
    { data: { choices: [{ index: 1, text: 'bye', finish_reason: 'stop' }] } },
    { data: { choices: [], usage: { total_tokens: 8 } } },
  ];

  const body = { choices: [{ index: 0, text: 'hello' }, { index: 1, text: 'goodbye' }] };
  assert.equal(parseResponse(body, chunks).content, 'hello');
  assert.equal(parseResponse(undefined, chunks).content, 'hello');
});

test('keeps text, reasoning and tool-call arguments from the same chat choice', () => {
  const chunks = [
    {
      choices: [
        {
          index: 1,
          delta: {
            content: 'other',
            reasoning_content: 'other thought',
            tool_calls: [{ index: 0, id: 'other', function: { name: 'other', arguments: '{}' } }],
          },
        },
        {
          index: 0,
          delta: {
            content: 'hel',
            reasoning_content: 'first',
            tool_calls: [{ index: 0, id: 'primary', function: { name: 'lookup', arguments: '{"id":' } }],
          },
        },
      ],
    },
    {
      choices: [
        {
          index: 0,
          delta: {
            content: 'lo',
            reasoning_content: ' thought',
            tool_calls: [{ index: 0, function: { arguments: '7}' } }],
          },
        },
      ],
    },
    { choices: [{ index: 1, delta: { content: ' reply', reasoning_content: ' tail' } }] },
  ];

  const expected = {
    content: 'hello',
    reasoning: 'first thought',
    toolCalls: [{ index: 0, id: 'primary', function: { name: 'lookup', arguments: '{"id":7}' } }],
  };
  const body = {
    choices: [
      { index: 1, message: { content: 'other reply' } },
      {
        index: 0,
        message: {
          content: 'hello',
          reasoning_content: 'first thought',
          tool_calls: expected.toolCalls,
        },
      },
    ],
  };

  assert.deepEqual(parseResponse(undefined, chunks), expected);
  assert.deepEqual(parseResponse(body, chunks), expected);
});

test('shows the lowest available choice in a partial stream without mixing candidates', () => {
  const first = { choices: [{ index: 2, text: 'other' }] };
  const second = { choices: [{ index: 1, text: 'pri' }] };
  const third = { choices: [{ index: 1, text: 'mary' }, { index: 2, text: ' reply' }] };
  assert.equal(parseResponse(undefined, [first]).content, 'other');
  assert.equal(parseResponse(undefined, [first, second, third]).content, 'primary');
});

test('uses the completed response when retained preview chunks only contain another choice', () => {
  const body = { choices: [{ index: 0, message: { content: 'primary reply' } }] };
  const chunks = [{ choices: [{ index: 1, delta: { content: 'partial alternative' } }] }];
  assert.equal(parseResponse(undefined, chunks).content, 'partial alternative');
  assert.equal(parseResponse(body, chunks).content, 'primary reply');
});

test('keeps positional preview behavior for older chunks without choice indices', () => {
  const chunks = [{ choices: [{ text: 'hel' }, { text: 'good' }] }, { choices: [{ text: 'lo' }] }];
  assert.equal(parseResponse(undefined, chunks).content, 'hello');
});

test('keeps other preview formats working without OpenAI choices', () => {
  const chunks = [
    { data: { type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'hel' } } },
    { data: { type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'lo' } } },
  ];
  assert.equal(parseResponse(undefined, chunks).content, 'hello');
});
