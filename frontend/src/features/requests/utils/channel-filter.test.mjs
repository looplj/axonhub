import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { buildRequestChannelWhereClause, matchesRequestChannelFilter } from './channel-filter.ts';

test('buildRequestChannelWhereClause returns undefined when no channels are selected', () => {
  assert.equal(buildRequestChannelWhereClause([]), undefined);
});

test('buildRequestChannelWhereClause matches both final channel and retried execution channels', () => {
  assert.deepEqual(buildRequestChannelWhereClause(['gid://axonhub/Channel/1']), {
    or: [
      { channelIDIn: ['gid://axonhub/Channel/1'] },
      { hasExecutionsWith: [{ channelIDIn: ['gid://axonhub/Channel/1'] }] },
    ],
  });

  assert.deepEqual(buildRequestChannelWhereClause(['gid://axonhub/Channel/1', 'gid://axonhub/Channel/2']), {
    or: [
      { channelIDIn: ['gid://axonhub/Channel/1', 'gid://axonhub/Channel/2'] },
      { hasExecutionsWith: [{ channelIDIn: ['gid://axonhub/Channel/1', 'gid://axonhub/Channel/2'] }] },
    ],
  });
});

test('matchesRequestChannelFilter matches final, retried, in-flight, and execution-less requests', () => {
  const chA = 'gid://axonhub/Channel/1';
  const chB = 'gid://axonhub/Channel/2';
  const chC = 'gid://axonhub/Channel/3';

  const retriedRequest = {
    channel: { id: chB },
    executions: {
      edges: [
        { node: { channel: { id: chB } } },
        { node: { channel: { id: chA } } },
      ],
    },
  };
  assert.equal(matchesRequestChannelFilter(retriedRequest, []), true);
  assert.equal(matchesRequestChannelFilter(retriedRequest, [chA]), true);
  assert.equal(matchesRequestChannelFilter(retriedRequest, [chB]), true);
  assert.equal(matchesRequestChannelFilter(retriedRequest, [chC]), false);

  const inFlightRequest = {
    channel: null,
    executions: {
      edges: [{ node: { channel: { id: chA } } }],
    },
  };
  assert.equal(matchesRequestChannelFilter(inFlightRequest, [chA]), true);
  assert.equal(matchesRequestChannelFilter(inFlightRequest, [chB]), false);

  const realtimeRequest = {
    channel: { id: chA },
    executions: { edges: [] },
  };
  assert.equal(matchesRequestChannelFilter(realtimeRequest, [chA]), true);
  assert.equal(matchesRequestChannelFilter(realtimeRequest, [chB]), false);
});

test('request list page and channel column consume the shared channel filter helpers', () => {
  const pageSource = readFileSync(new URL('../index.tsx', import.meta.url), 'utf8');
  assert.match(pageSource, /buildRequestChannelWhereClause\(channelFilter\)/);
  assert.doesNotMatch(pageSource, /where\.channelIDIn\s*=\s*channelFilter/);

  const columnsSource = readFileSync(new URL('../components/requests-columns.tsx', import.meta.url), 'utf8');
  assert.match(columnsSource, /matchesRequestChannelFilter\(row\.original/);
});
