// 职责: 构造包含历史重试渠道的请求筛选条件，并提供对应的前端行匹配辅助。
// 关联文件:
//   frontend/src/features/requests/index.tsx
//   frontend/src/features/requests/components/requests-columns.tsx
//   frontend/src/features/requests/data/requests.ts
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   必须同时匹配 requests.channel_id 与 hasExecutionsWith，以兼容无 execution 记录的请求（如 Realtime 或已被 GC 清理的执行记录）以及尚未落库 channel_id 的处理中请求。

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

export function buildRequestChannelWhereClause(channelIDs: string[]): RequestChannelWhereClause | undefined {
  if (channelIDs.length === 0) {
    return undefined;
  }

  return {
    or: [{ channelIDIn: channelIDs }, { hasExecutionsWith: [{ channelIDIn: channelIDs }] }],
  };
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
