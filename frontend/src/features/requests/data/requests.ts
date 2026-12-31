import { useQuery, useQueryClient } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { useTranslation } from 'react-i18next';
import { useSelectedProjectId } from '@/stores/projectStore';
import { useErrorHandler } from '@/hooks/use-error-handler';
import { useRequestPermissions } from '../../../hooks/useRequestPermissions';
import {
  Request,
  RequestConnection,
  RequestExecutionConnection,
  requestConnectionSchema,
  requestExecutionConnectionSchema,
  requestSchema,
} from './schema';

// Dynamic GraphQL query builder
function buildRequestsQuery(
  permissions: { canViewApiKeys: boolean; canViewChannels: boolean; canViewCallerUser: boolean },
  options?: { includeRequestBodySize?: boolean }
) {
  const apiKeyFields = permissions.canViewApiKeys
    ? `
          apiKey {
            id
            name${permissions.canViewCallerUser ? `
            user {
              firstName
              lastName
            }` : ''}
          }`
    : '';

  const requestChannelFields = permissions.canViewChannels
    ? `
                channel {
                  id
                  name
                }`
    : '';

  const executionChannelFields = permissions.canViewChannels
    ? `
                  channel {
                    id
                    name
                  }
                  channelAPIKeyIndex`
    : '';

  const requestBodySizesSelection = options?.includeRequestBodySize
    ? `
        requestBodySizes {
          requestID
          requestBodySize
        }`
    : '';

  return `
    query GetRequests($input: QueryRequestInput!) {
      queryRequests(input: $input) {${requestBodySizesSelection}
        edges {
          node {
            id
            createdAt
            updatedAt${apiKeyFields}${requestChannelFields}
            source
            modelID
            format
            reasoningEffort
            stream
            status
            clientIP
            userAgent
            metricsLatencyMs
            metricsFirstTokenLatencyMs
            metricsReasoningDurationMs
            executions(first: 10, orderBy: { field: CREATED_AT, direction: DESC }) {
              edges {
                node {
                  id
                  createdAt
                  modelID
                  upstreamModelID
                  format
                  status
                  reasoningEffort
                  passThroughApplied${executionChannelFields}
                }
                cursor
              }
            }
            usageLogs(first: 1) {
              edges {
                node {
                  id
                  modelID
                  promptTokens
                  completionTokens
                  completionReasoningTokens
                  totalTokens
                  promptCachedTokens
                  promptWriteCachedTokens
                  totalCost
                  costPriceReferenceID
                }
              }
            }
          }
          cursor
        }
        pageInfo {
          hasNextPage
          hasPreviousPage
          startCursor
          endCursor
        }
      }
    }
  `;
}

function buildRequestDetailQuery(permissions: { canViewApiKeys: boolean; canViewChannels: boolean; canViewCallerUser: boolean }) {
  const apiKeyFields = permissions.canViewApiKeys
    ? `
          apiKey {
            id
            name${permissions.canViewCallerUser ? `
            user {
              firstName
              lastName
            }` : ''}
        }`
    : '';

  const requestChannelFields = permissions.canViewChannels
    ? `
          channel {
            id
            name
          }`
    : '';

  return `
    query GetRequestDetail($id: ID!) {
      node(id: $id) {
        ... on Request {
          id
          createdAt
          updatedAt${apiKeyFields}${requestChannelFields}
          source
          modelID
          stream
          clientIP
          userAgent
          projectID
          dataStorageID
          contentSaved
          contentStorageKey
          requestHeaders
          responseHeaders
          requestBody
          responseBody
          responseChunks
          status
          format
          metricsReasoningDurationMs
          usageLogs(first: 1) {
            edges {
              node {
                  id
                  promptTokens
                  completionTokens
                  completionReasoningTokens
                  totalTokens
                  promptCachedTokens
                  promptWriteCachedTokens
                  totalCost
                  costPriceReferenceID
                }
            }
          }
        }
      }
    }
  `;
}

function buildRequestDetailPollingQuery(permissions: { canViewApiKeys: boolean; canViewChannels: boolean; canViewCallerUser: boolean }) {
  const apiKeyFields = permissions.canViewApiKeys
    ? `
          apiKey {
            id
            name${permissions.canViewCallerUser ? `
            user {
              firstName
              lastName
            }` : ''}
        }`
    : '';

  const requestChannelFields = permissions.canViewChannels
    ? `
          channel {
            id
            name
          }`
    : '';

  return `
    query GetRequestDetailPolling($id: ID!) {
      node(id: $id) {
        ... on Request {
          id
          createdAt
          updatedAt${apiKeyFields}${requestChannelFields}
          source
          modelID
          stream
          clientIP
          projectID
          dataStorageID
          contentSaved
          contentStorageKey
          responseHeaders
          status
          format
          metricsReasoningDurationMs
        }
      }
    }
  `;
}

function buildRequestExecutionsQuery(permissions: { canViewChannels: boolean }) {
  const channelFields = permissions.canViewChannels
    ? `
              channel {
                  id
                  name
                  type
                  baseURL
              }
              channelAPIKeySuffix
              channelAPIKeyIndex`
    : '';

  return `
    query GetRequestExecutions(
      $requestID: ID!
      $first: Int
      $after: Cursor
      $orderBy: RequestExecutionOrder
      $where: RequestExecutionWhereInput
    ) {
      node(id: $requestID) {
        ... on Request {
          executions(first: $first, after: $after, orderBy: $orderBy, where: $where) {
            edges {
              node {
                id
                createdAt
                updatedAt
                requestID${channelFields}
                modelID
                upstreamModelID
                projectID
                dataStorageID
                requestHeaders
                responseHeaders
                requestBody
                responseBody
                responseChunks
                errorMessage
                responseStatusCode
                status
                format
                reasoningEffort
                stream
                requestURL
                passThroughApplied
                metricsFirstTokenLatencyMs
                metricsReasoningDurationMs
              }
              cursor
            }
            pageInfo {
              hasNextPage
              hasPreviousPage
              startCursor
              endCursor
            }
            totalCount
          }
        }
      }
    }
  `;
}

// Query hooks
export function useRequests(variables?: {
  first?: number;
  after?: string;
  last?: number;
  before?: string;
  orderBy?: { field: 'CREATED_AT'; direction: 'ASC' | 'DESC' };
  hasRetries?: boolean;
  includeRequestBodySize?: boolean;
  where?: {
    status?: string;
    source?: string;
    channelID?: string;
    channelIDIn?: string[];
    statusIn?: string[];
    sourceIn?: string[];
    projectID?: string;
    hasExecutionsWith?: Array<{
      channelID?: string;
      channelIDIn?: string[];
      [key: string]: any;
    }>;
    or?: Array<Record<string, any>>;
    [key: string]: any;
  };
}, options?: { projectId?: string | null; scopeToSelectedProject?: boolean; enabled?: boolean }) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();
  const permissions = useRequestPermissions();
  const selectedProjectId = useSelectedProjectId();
  const scopeToSelectedProject = options?.scopeToSelectedProject ?? true;
  const projectId = options?.projectId !== undefined ? options.projectId : selectedProjectId;
  const enabled = options?.enabled ?? true;
  const { includeRequestBodySize = false, ...queryVariables } = variables ?? {};

  return useQuery({
    queryKey: ['requests', variables, permissions, projectId, scopeToSelectedProject],
    queryFn: async () => {
      try {
        const query = buildRequestsQuery(permissions, { includeRequestBodySize });
        const headers = projectId ? { 'X-Project-ID': projectId } : undefined;

        // Add project filter if project scoping is enabled
        const mergedWhere: Record<string, any> = {
          ...queryVariables.where,
          ...(scopeToSelectedProject && projectId && { projectID: projectId }),
        };
        const input = {
          ...queryVariables,
          where: Object.keys(mergedWhere).length > 0 ? mergedWhere : undefined,
        };

        const data = await graphqlRequest<{ queryRequests: RequestConnection }>(query, { input }, headers);
        const connection = requestConnectionSchema.parse(data?.queryRequests);
        if (connection.requestBodySizes) {
          const sizeByRequestId = new Map(connection.requestBodySizes.map((item) => [item.requestID, item.requestBodySize]));
          connection.edges = connection.edges.map((edge) => ({
            ...edge,
            node: {
              ...edge.node,
              requestBodySize: sizeByRequestId.get(edge.node.id) ?? null,
            },
          }));
        }
        return connection;
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    enabled,
    refetchOnWindowFocus: false,
  });
}

export function useRequest(
  id: string,
  options?: {
    projectId?: string | null;
    enabled?: boolean;
    disableAutoRefresh?: boolean;
  }
) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();
  const permissions = useRequestPermissions();
  const selectedProjectId = useSelectedProjectId();
  const queryClient = useQueryClient();
  const projectId = options?.projectId !== undefined ? options.projectId : selectedProjectId;
  const enabled = options?.enabled ?? true;

  const queryKey = ['request', id, permissions, projectId] as const;

  return useQuery({
    queryKey,
    queryFn: async () => {
      try {
        const headers = projectId ? { 'X-Project-ID': projectId } : undefined;
        const previousRequest = queryClient.getQueryData<Request>(queryKey);
        const shouldUseLightweightPolling = previousRequest?.status === 'processing';

        const query = shouldUseLightweightPolling
          ? buildRequestDetailPollingQuery(permissions)
          : buildRequestDetailQuery(permissions);

        const data = await graphqlRequest<{ node: Request }>(query, { id }, headers);
        if (!data.node) {
          throw new Error('Request not found');
        }

        const parsedRequest = requestSchema.parse(data.node);

        if (!shouldUseLightweightPolling) {
          return parsedRequest;
        }

        if (parsedRequest.status !== 'processing') {
          const fullData = await graphqlRequest<{ node: Request }>(buildRequestDetailQuery(permissions), { id }, headers);
          if (!fullData.node) {
            throw new Error('Request not found');
          }
          return requestSchema.parse(fullData.node);
        }

        return requestSchema.parse({
          ...previousRequest,
          ...parsedRequest,
          requestHeaders: previousRequest?.requestHeaders,
          requestBody: previousRequest?.requestBody,
          responseBody: previousRequest?.responseBody,
          responseChunks: previousRequest?.responseChunks,
          usageLogs: previousRequest?.usageLogs,
        });
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    enabled: enabled && !!id,
    refetchInterval: (query) => {
      if (options?.disableAutoRefresh) {
        return false;
      }

      return query.state.data?.status === 'processing' ? 2000 : false;
    },
  });
}

/**
 * Imperative (non-hook) fetch of a page of requests for drawer navigation.
 * direction 'older' fetches the page after endCursor (older in DESC order).
 * direction 'newer' fetches the page before startCursor (newer in DESC order).
 */
export async function fetchAdjacentRequestPage(params: {
  cursor: string;
  direction: 'older' | 'newer';
  pageSize: number;
  where?: Record<string, any>;
  hasRetries?: boolean;
  permissions: { canViewApiKeys: boolean; canViewChannels: boolean; canViewCallerUser: boolean };
  projectId?: string | null;
}): Promise<{ requests: Request[]; pageInfo: RequestConnection['pageInfo'] }> {
  const query = buildRequestsQuery(params.permissions);
  const variables =
    params.direction === 'older'
      ? { first: params.pageSize, after: params.cursor }
      : { last: params.pageSize, before: params.cursor };

  const where: Record<string, any> = { ...params.where };
  if (params.projectId) where.projectID = params.projectId;

  const headers = params.projectId ? { 'X-Project-ID': params.projectId } : undefined;
  const input = {
    ...variables,
    where: Object.keys(where).length > 0 ? where : undefined,
    ...(params.hasRetries !== undefined && { hasRetries: params.hasRetries }),
    orderBy: { field: 'CREATED_AT', direction: 'DESC' },
  };
  const data = await graphqlRequest<{ queryRequests: RequestConnection }>(query, { input }, headers);
  const result = requestConnectionSchema.parse(data?.queryRequests);
  return { requests: result.edges.map((e) => e.node), pageInfo: result.pageInfo };
}

export function useRequestExecutions(
  requestID: string,
  variables?: {
    first?: number;
    after?: string;
    orderBy?: { field: 'CREATED_AT'; direction: 'ASC' | 'DESC' };
    where?: Record<string, any>;
  },
  options?: { projectId?: string | null }
) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();
  const permissions = useRequestPermissions();
  const selectedProjectId = useSelectedProjectId();
  const projectId = options?.projectId !== undefined ? options.projectId : selectedProjectId;

  return useQuery({
    queryKey: ['request-executions', requestID, variables, permissions, projectId],
    queryFn: async () => {
      try {
        const query = buildRequestExecutionsQuery(permissions);
        const headers = projectId ? { 'X-Project-ID': projectId } : undefined;
        const finalVariables = {
          requestID,
          ...variables,
        };
        const data = await graphqlRequest<{ node: { executions: RequestExecutionConnection } }>(query, finalVariables, headers);
        return requestExecutionConnectionSchema.parse(data?.node?.executions);
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    enabled: !!requestID,
  });
}
