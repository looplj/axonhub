// 职责: 构造请求列表的渠道与重试状态筛选条件，并提供对应的前端行匹配辅助。
// 关联文件:
//   frontend/src/features/requests/index.tsx
//   frontend/src/features/requests/components/data-table-toolbar.tsx
//   frontend/src/features/requests/components/requests-columns.tsx
//   frontend/src/features/requests/data/requests.ts
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   渠道筛选必须同时匹配 requests.channel_id 与 hasExecutionsWith，以兼容无 execution 记录的请求（如 Realtime 或已被 GC 清理的执行记录）以及尚未落库 channel_id 的处理中请求。
//   状态筛选中的 retried 是虚拟筛选项，与具体状态同时选中时按 AND 语义组合（statusIn 且 hasRetries）。

export const REQUEST_STATUS_FILTER_RETRIED = 'retried' as const;

export type RequestChannelWhereClause = {
  or: [{ channelIDIn: string[] }, { hasExecutionsWith: [{ channelIDIn: string[] }] }];
};

export interface RequestChannelMatchTarget {
  channel?: { id?: string | null } | null;
  executions?: {
    edges?: Array<{
      node?: {
        channel?: { id?: string | null } | null;
      } | null;
    } | null> | null;
  } | null;
}

export interface RequestStatusMatchTarget {
  status?: string | null;
  executions?: {
    edges?: Array<unknown> | null;
  } | null;
}

export function buildRequestChannelWhereClause(channelIDs: string[]): RequestChannelWhereClause | undefined {
  if (channelIDs.length === 0) {
    return undefined;
  }

  return {
    or: [{ channelIDIn: channelIDs }, { hasExecutionsWith: [{ channelIDIn: channelIDs }] }],
  };
}

export function splitRequestStatusFilter(statusFilter: string[]): {
  statuses: string[];
  hasRetries: true | undefined;
} {
  const statuses: string[] = [];
  let hasRetries = false;

  for (const status of statusFilter) {
    if (status === REQUEST_STATUS_FILTER_RETRIED) {
      hasRetries = true;
      continue;
    }
    if (status && !statuses.includes(status)) {
      statuses.push(status);
    }
  }

  return {
    statuses,
    hasRetries: hasRetries ? true : undefined,
  };
}

export function requestHasRetries(request: Pick<RequestStatusMatchTarget, 'executions'>): boolean {
  return (request.executions?.edges?.length ?? 0) > 1;
}

export function matchesRequestChannelFilter(
  request: RequestChannelMatchTarget,
  selectedChannelIDs: string[]
): boolean {
  if (selectedChannelIDs.length === 0) {
    return true;
  }

  if (request.channel?.id && selectedChannelIDs.includes(request.channel.id)) {
    return true;
  }

  return (
    request.executions?.edges?.some((edge) => {
      const channelID = edge?.node?.channel?.id;
      return !!channelID && selectedChannelIDs.includes(channelID);
    }) ?? false
  );
}

export function matchesRequestStatusFilter(
  request: RequestStatusMatchTarget,
  selectedStatuses: string[]
): boolean {
  if (selectedStatuses.length === 0) {
    return true;
  }

  const { statuses, hasRetries } = splitRequestStatusFilter(selectedStatuses);
  if (hasRetries && !requestHasRetries(request)) {
    return false;
  }
  if (statuses.length > 0) {
    return !!request.status && statuses.includes(request.status);
  }
  return true;
}
