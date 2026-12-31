import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import {
  REQUEST_STATUS_FILTER_RETRIED,
  buildRequestChannelWhereClause,
  matchesRequestChannelFilter,
  matchesRequestStatusFilter,
  requestHasRetries,
  splitRequestStatusFilter,
} from './request-filters.ts';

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

test('splitRequestStatusFilter separates virtual retried filter from request statuses', () => {
  assert.deepEqual(splitRequestStatusFilter([]), { statuses: [], hasRetries: undefined });
  assert.deepEqual(splitRequestStatusFilter([REQUEST_STATUS_FILTER_RETRIED]), { statuses: [], hasRetries: true });
  assert.deepEqual(splitRequestStatusFilter(['completed', 'failed']), {
    statuses: ['completed', 'failed'],
    hasRetries: undefined,
  });
  assert.deepEqual(splitRequestStatusFilter(['completed', REQUEST_STATUS_FILTER_RETRIED, 'completed']), {
    statuses: ['completed'],
    hasRetries: true,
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

test('matchesRequestStatusFilter handles retried alone and combined with statuses', () => {
  const singleCompleted = { status: 'completed', executions: { edges: [{}] } };
  const retriedCompleted = { status: 'completed', executions: { edges: [{}, {}] } };
  const retriedFailed = { status: 'failed', executions: { edges: [{}, {}] } };
  const realtimeCompleted = { status: 'completed', executions: { edges: [] } };

  assert.equal(requestHasRetries(singleCompleted), false);
  assert.equal(requestHasRetries(retriedCompleted), true);
  assert.equal(requestHasRetries(realtimeCompleted), false);

  assert.equal(matchesRequestStatusFilter(singleCompleted, [REQUEST_STATUS_FILTER_RETRIED]), false);
  assert.equal(matchesRequestStatusFilter(retriedCompleted, [REQUEST_STATUS_FILTER_RETRIED]), true);
  assert.equal(matchesRequestStatusFilter(retriedFailed, [REQUEST_STATUS_FILTER_RETRIED]), true);
  assert.equal(matchesRequestStatusFilter(realtimeCompleted, [REQUEST_STATUS_FILTER_RETRIED]), false);

  assert.equal(matchesRequestStatusFilter(singleCompleted, ['completed', REQUEST_STATUS_FILTER_RETRIED]), false);
  assert.equal(matchesRequestStatusFilter(retriedCompleted, ['completed', REQUEST_STATUS_FILTER_RETRIED]), true);
  assert.equal(matchesRequestStatusFilter(retriedFailed, ['completed', REQUEST_STATUS_FILTER_RETRIED]), false);
  assert.equal(matchesRequestStatusFilter(retriedFailed, ['failed', REQUEST_STATUS_FILTER_RETRIED]), true);
});

test('request list UI, drawer navigation, and locales wire channel and retried filters consistently', () => {
  const pageSource = readFileSync(new URL('../index.tsx', import.meta.url), 'utf8');
  assert.match(pageSource, /buildRequestChannelWhereClause\(channelFilter\)/);
  assert.match(pageSource, /splitRequestStatusFilter\(statusFilter\)/);
  assert.match(pageSource, /queryHasRetries=\{hasRetries\}/);
  assert.doesNotMatch(pageSource, /where\.channelIDIn\s*=\s*channelFilter/);

  const toolbarSource = readFileSync(new URL('../components/data-table-toolbar.tsx', import.meta.url), 'utf8');
  assert.match(toolbarSource, /value:\s*REQUEST_STATUS_FILTER_RETRIED/);
  assert.match(toolbarSource, /t\('requests\.status\.retried'\)/);

  const columnsSource = readFileSync(new URL('../components/requests-columns.tsx', import.meta.url), 'utf8');
  assert.match(columnsSource, /matchesRequestChannelFilter\(row\.original/);
  assert.match(columnsSource, /matchesRequestStatusFilter\(row\.original/);

  const requestsDataSource = readFileSync(new URL('../data/requests.ts', import.meta.url), 'utf8');
  assert.match(requestsDataSource, /queryRequests\(input:\s*\$input\)/);

  const drawerSource = readFileSync(new URL('../components/request-body-drawer.tsx', import.meta.url), 'utf8');
  assert.match(drawerSource, /hasRetries:\s*queryHasRetries/);

  for (const locale of ['en', 'zh-CN']) {
    const messages = JSON.parse(readFileSync(new URL(`../../../locales/${locale}/requests.json`, import.meta.url), 'utf8'));
    assert.ok(messages['requests.status.retried'], `${locale} must define requests.status.retried`);
  }
});
