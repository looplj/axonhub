import assert from 'node:assert/strict';
import test from 'node:test';
import { getApiPath } from './curl-paths.ts';
import { escapeShellValue } from './curl-shell.ts';
import { hasDiscardedMedia, isDiscardedMedia } from '../../../lib/discarded-media.ts';

test('uses the Interactions endpoint without a model in the path', () => {
  assert.equal(getApiPath('gemini/interactions', { model: '3.8-flash' }), '/v1beta/interactions');
});

test('uses the ZenMux native video endpoint for generated cURL', () => {
  assert.equal(getApiPath('zenmux/video'), '/v1/videos');
});

test('keeps OpenAI video cURL on the existing video endpoint', () => {
  assert.equal(getApiPath('openai/video'), '/v1/videos');
});

test('uses the Seedance task endpoint for generated cURL', () => {
  assert.equal(getApiPath('seedance/video'), '/api/v3/contents/generations/tasks');
});

test('shell-escapes model-derived URLs in generated cURL', () => {
  assert.equal(
    escapeShellValue("https://example.com/models/a'b:generateContent"),
    "https://example.com/models/a'\\''b:generateContent",
  );
});

const discarded = '[AxonHub: Base64 media discarded]';

test('identifies discarded media in nested request bodies', () => {
  const body = { contents: [{ parts: [{ text: 'Describe the image' }, { inlineData: { mimeType: 'image/png', data: discarded } }] }] };
  assert.equal(hasDiscardedMedia(body), true);
  assert.equal(hasDiscardedMedia({ input: [{ type: 'input_video', video_url: `${discarded} video/mp4` }] }), true);
  body.contents[0].parts[1].inlineData.data = 'aGVsbG8=';
  body.contents[0].parts[0].text = `What does ${discarded} mean?`;
  assert.equal(hasDiscardedMedia(body), false);
  assert.equal(hasDiscardedMedia({ input: discarded, messages: [{ content: [{ text: discarded }] }] }), false);
  assert.equal(hasDiscardedMedia({ type: 'tool_use', input: { data: discarded } }), false);
  assert.equal(hasDiscardedMedia({ image: [`${discarded} image/png`] }), true);
});

test('identifies discarded trace media with or without a data URL wrapper', () => {
  assert.equal(isDiscardedMedia(discarded), true);
  assert.equal(isDiscardedMedia(`${discarded} video/mp4`), true);
  assert.equal(isDiscardedMedia(`data:image/png;base64,${discarded}`), true);
  assert.equal(isDiscardedMedia(`data:image/png;base64,${discarded} image/png`), true);
  assert.equal(isDiscardedMedia(`${discarded} is an audit marker`), false);
  assert.equal(isDiscardedMedia('data:image/png;base64,aGVsbG8='), false);
  assert.equal(isDiscardedMedia(`https://example.com/${discarded}`), false);
});
