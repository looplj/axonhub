import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';

// Pin password-manager autofill opt-out semantics for the channel dialog:
// Base URL must use type='url' (ignored by Bitwarden's field collector) and no
// field in the channel dialog may use autoComplete='new-password', which triggers
// Bitwarden's "Save to Bitwarden" new-password heuristic on non-login inputs.
const dialogSource = readFileSync(new URL('./channels-action-dialog.tsx', import.meta.url), 'utf8');
const dialogAst = ts.createSourceFile('channels-action-dialog.tsx', dialogSource, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);

function getJsxElements() {
  const elements = [];
  function visit(node) {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      elements.push(node);
    }
    ts.forEachChild(node, visit);
  }
  visit(dialogAst);
  return elements;
}

function getAttrValue(element, attrName) {
  for (const prop of element.attributes.properties) {
    if (!ts.isJsxAttribute(prop)) continue;
    if (prop.name.getText(dialogAst) !== attrName) continue;
    if (!prop.initializer) return true;
    if (ts.isStringLiteral(prop.initializer)) return prop.initializer.text;
    return prop.initializer.getText(dialogAst);
  }
  return undefined;
}

test('channel form disables native HTML5 validation so type="url" delegates to Zod', () => {
  const form = getJsxElements().find((el) => el.tagName.getText(dialogAst) === 'form' && getAttrValue(el, 'id') === 'channel-form');
  assert.ok(form, 'channel-form must exist');
  assert.equal(getAttrValue(form, 'noValidate'), true, 'channel-form must set noValidate');
});

test('Base URL input uses type="url" and password-manager ignore attributes', () => {
  const baseUrlInput = getJsxElements().find((el) => getAttrValue(el, 'data-testid') === 'channel-base-url-input');
  assert.ok(baseUrlInput, 'channel-base-url-input must exist');
  assert.equal(getAttrValue(baseUrlInput, 'type'), 'url', 'Base URL input must use type="url" so Bitwarden skips it');
  assert.equal(getAttrValue(baseUrlInput, 'autoComplete'), 'off');
  assert.equal(getAttrValue(baseUrlInput, 'data-bwignore'), 'true');
  assert.equal(getAttrValue(baseUrlInput, 'data-1p-ignore'), 'true');
  assert.equal(getAttrValue(baseUrlInput, 'data-lpignore'), 'true');
  assert.equal(getAttrValue(baseUrlInput, 'data-form-type'), 'other');
});

test('no field in channels-action-dialog uses autoComplete="new-password"', () => {
  const offending = getJsxElements().filter((el) => getAttrValue(el, 'autoComplete') === 'new-password');
  assert.equal(offending.length, 0, 'autoComplete="new-password" must not be used on non-login channel fields');
});

test('API key and quota cookie inputs set autoComplete="off" and password-manager ignore attributes', () => {
  const elements = getJsxElements();
  const checkedTestIds = ['channel-api-key-input', 'channel-commandcode-auth-cookie-input', 'channel-ollama-auth-cookie-input'];

  for (const testId of checkedTestIds) {
    const matched = elements.filter((el) => getAttrValue(el, 'data-testid') === testId);
    assert.ok(matched.length > 0, `${testId} must exist`);
    for (const el of matched) {
      assert.equal(getAttrValue(el, 'autoComplete'), 'off', `${testId} must use autoComplete="off"`);
      assert.equal(getAttrValue(el, 'data-bwignore'), 'true', `${testId} must set data-bwignore="true"`);
      assert.equal(getAttrValue(el, 'data-1p-ignore'), 'true', `${testId} must set data-1p-ignore="true"`);
      assert.equal(getAttrValue(el, 'data-lpignore'), 'true', `${testId} must set data-lpignore="true"`);
      assert.equal(getAttrValue(el, 'data-form-type'), 'other', `${testId} must set data-form-type="other"`);
    }
  }
});
