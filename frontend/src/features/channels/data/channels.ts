import { useEffect } from 'react';
import { z } from 'zod';
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { pageInfoSchema } from '@/gql/pagination';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { useSelectedProjectId } from '@/stores/projectStore';
import { useErrorHandler } from '@/hooks/use-error-handler';
import { mergeChannelSettingsForUpdate } from '../utils/merge';
import { shouldNotifyChannelQueryError } from './channel-query-error';
import {
  Channel,
  ChannelConnection,
  ChannelSummaryConnection,
  CreateChannelInput,
  UpdateChannelInput,
  channelConnectionSchema,
  channelSchema,
  channelEndpointsResponseSchema,
  BulkImportChannelsInput,
  BulkImportChannelsResult,
  bulkImportChannelsResultSchema,
  BulkUpdateChannelOrderingInput,
  BulkUpdateChannelOrderingResult,
  bulkUpdateChannelOrderingResultSchema,
  BulkUpdateChannelAutoDisableInput,
  BulkUpdateChannelAutoDisablePayload,
  bulkUpdateChannelAutoDisablePayloadSchema,
  ChannelAutoDisableCopySource,
  channelAutoDisableCopySourceSchema,
  channelSummaryConnectionSchema,
  ChannelSettings,
  ProxyConfig,
  ChannelPolicies,
  ChannelModelPrice,
  ModelPrice,
  SaveChannelModelPriceInput,
  channelModelPriceSchema,
  TestChannelAPIKeysPayload,
  testChannelAPIKeysPayloadSchema,
  TestAPIKeyResult,
  testAPIKeyResultSchema,
  DetectedChannelEndpoint,
  detectedChannelEndpointSchema,
} from './schema';

const QUERY_CHANNEL_NAMES_QUERY = `
  query QueryChannelNames($input: QueryChannelInput!) {
    queryChannels(input: $input) {
      edges {
        node {
          name
        }
        cursor
      }
      pageInfo {
        hasNextPage
        endCursor
      }
    }
  }
`;

const channelNamesConnectionSchema = z.object({
  edges: z.array(
    z.object({
      node: z.object({
        name: z.string(),
      }),
      cursor: z.string(),
    })
  ),
  pageInfo: pageInfoSchema.pick({
    hasNextPage: true,
    endCursor: true,
  }),
});

const CREATE_CHANNEL_MUTATION = `
  mutation CreateChannel($input: CreateChannelInput!) {
    createChannel(input: $input) {
      id
      type
      createdAt
      updatedAt
      baseURL
      name
      status
      policies {
        stream
        apiKeyAutoDisableMode
        apiKeyAutoDisableRules {
          statusCodes
          keywordPatterns
          times
          action
          disableDurationMinutes
          disableUntilCron
          disableUntilTimezone
        }
        scheduledDisable {
          disableCron
          disableTimezone
          reenableMode
          reenableCron
          reenableTimezone
        }
      }
      supportedModels
      autoSyncSupportedModels
      autoSyncModelPattern
      manualModels
      tags
      defaultTestModel
      settings {
        realtime { enabled protocol baseURL path handshakeTimeoutMs clientEventsPerSecond }
        extraModelPrefix
        modelMappings {
          from
          to
        }
        autoTrimedModelPrefixes
        hideOriginalModels
        hideMappedModels
        lowercaseModelId
        syncModelPrices
        quotaRoutingMode
        proxy {
          type
          url
          username
          password
          disableConnectionReuse
        }
        transformOptions {
          forceArrayInstructions
          forceArrayInputs
          forceArrayStop
          replaceDeveloperRoleWithSystem
          reasoningEffortMapping { from to }
          maxImages
          imagePruneBatchSize
        }
        passThroughUserAgent
        preferResponsesWebSocket
        passThroughBody
        responseTimeout {
          mode
          streamFirstEventTimeoutSeconds
          nonStreamResponseTimeoutSeconds
        }
        retryableStatusCodes
        apiKeyStrategy
        apiKeyRoundRobinSwitchAfter
        retryableErrorPatterns {
          pattern
          regex
        }
        maxSingleChannelRetries
        modelProtocols {
          model
          apiFormats
          enabled
        }
        providerQuota {
          commandCode {
            authCookie
          }
          ollama {
            authCookie
          }
        }
        commandCodeCompatibility {
          enabled
          models
        }
      }
      orderingWeight
      remark
      defaultEndpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
      endpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
    }
  }
`;

const DUPLICATE_CHANNEL_MUTATION = `
  mutation DuplicateChannel($sourceID: ID!, $input: CreateChannelInput!) {
    duplicateChannel(sourceID: $sourceID, input: $input) {
      id
      type
      createdAt
      updatedAt
      baseURL
      name
      status
      policies {
        stream
        apiKeyAutoDisableMode
        apiKeyAutoDisableRules {
          statusCodes
          keywordPatterns
          times
          action
          disableDurationMinutes
          disableUntilCron
          disableUntilTimezone
        }
        scheduledDisable {
          disableCron
          disableTimezone
          reenableMode
          reenableCron
          reenableTimezone
        }
      }
      supportedModels
      autoSyncSupportedModels
      autoSyncModelPattern
      manualModels
      tags
      defaultTestModel
      settings {
        realtime { enabled protocol baseURL path handshakeTimeoutMs clientEventsPerSecond }
        extraModelPrefix
        modelMappings {
          from
          to
        }
        autoTrimedModelPrefixes
        hideOriginalModels
        hideMappedModels
        lowercaseModelId
        syncModelPrices
        quotaRoutingMode
        proxy {
          type
          url
          username
          password
          disableConnectionReuse
        }
        transformOptions {
          forceArrayInstructions
          forceArrayInputs
          forceArrayStop
          replaceDeveloperRoleWithSystem
          reasoningEffortMapping { from to }
          maxImages
          imagePruneBatchSize
        }
        passThroughUserAgent
        preferResponsesWebSocket
        passThroughBody
        responseTimeout {
          mode
          streamFirstEventTimeoutSeconds
          nonStreamResponseTimeoutSeconds
        }
        retryableStatusCodes
        apiKeyStrategy
        apiKeyRoundRobinSwitchAfter
        retryableErrorPatterns {
          pattern
          regex
        }
        maxSingleChannelRetries
        modelProtocols {
          model
          apiFormats
          enabled
        }
        providerQuota {
          commandCode {
            authCookie
          }
          ollama {
            authCookie
          }
        }
        commandCodeCompatibility {
          enabled
          models
        }
      }
      orderingWeight
      remark
      defaultEndpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
      endpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
    }
  }
`;

const BULK_CREATE_CHANNELS_MUTATION = `
  mutation BulkCreateChannels($input: BulkCreateChannelsInput!) {
    bulkCreateChannels(input: $input) {
      id
      type
      createdAt
      updatedAt
      baseURL
      name
      status
      policies {
        stream
        apiKeyAutoDisableMode
        apiKeyAutoDisableRules {
          statusCodes
          keywordPatterns
          times
          action
          disableDurationMinutes
          disableUntilCron
          disableUntilTimezone
        }
        scheduledDisable {
          disableCron
          disableTimezone
          reenableMode
          reenableCron
          reenableTimezone
        }
      }
      supportedModels
      autoSyncSupportedModels
      autoSyncModelPattern
      manualModels
      tags
      defaultTestModel
      settings {
        realtime { enabled protocol baseURL path handshakeTimeoutMs clientEventsPerSecond }
        extraModelPrefix
        modelMappings {
          from
          to
        }
        autoTrimedModelPrefixes
        hideOriginalModels
        hideMappedModels
        lowercaseModelId
        syncModelPrices
        quotaRoutingMode
        proxy {
          type
          url
          username
          password
          disableConnectionReuse
        }
        transformOptions {
          forceArrayInstructions
          forceArrayInputs
          forceArrayStop
          replaceDeveloperRoleWithSystem
          reasoningEffortMapping { from to }
          maxImages
          imagePruneBatchSize
        }
        passThroughUserAgent
        preferResponsesWebSocket
        passThroughBody
        responseTimeout {
          mode
          streamFirstEventTimeoutSeconds
          nonStreamResponseTimeoutSeconds
        }
        retryableStatusCodes
        apiKeyStrategy
        apiKeyRoundRobinSwitchAfter
        retryableErrorPatterns {
          pattern
          regex
        }
        maxSingleChannelRetries
        modelProtocols {
          model
          apiFormats
          enabled
        }
        providerQuota {
          commandCode {
            authCookie
          }
          ollama {
            authCookie
          }
        }
        commandCodeCompatibility {
          enabled
          models
        }
      }
      orderingWeight
      remark
      defaultEndpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
      endpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
    }
  }
`;

const CHANNEL_FIELDS_FRAGMENT = `
  fragment ChannelMutationFields on Channel {
      id
      type
      createdAt
      updatedAt
      baseURL
      name
      status
      policies {
        stream
        apiKeyAutoDisableMode
        apiKeyAutoDisableRules {
          statusCodes
          keywordPatterns
          times
          action
          disableDurationMinutes
          disableUntilCron
          disableUntilTimezone
        }
        scheduledDisable {
          disableCron
          disableTimezone
          reenableMode
          reenableCron
          reenableTimezone
        }
      }
      supportedModels
      autoSyncSupportedModels
      autoSyncModelPattern
      manualModels
      tags
      defaultTestModel
      settings {
        realtime { enabled protocol baseURL path handshakeTimeoutMs clientEventsPerSecond }
        extraModelPrefix
        modelMappings {
          from
          to
        }
        autoTrimedModelPrefixes
        hideOriginalModels
        hideMappedModels
        lowercaseModelId
        syncModelPrices
        quotaRoutingMode
        proxy {
          type
          url
          username
          password
          disableConnectionReuse
        }
        transformOptions {
          forceArrayInstructions
          forceArrayInputs
          forceArrayStop
          replaceDeveloperRoleWithSystem
          reasoningEffortMapping { from to }
          maxImages
          imagePruneBatchSize
        }
        passThroughUserAgent
        preferResponsesWebSocket
        passThroughBody
        responseTimeout {
          mode
          streamFirstEventTimeoutSeconds
          nonStreamResponseTimeoutSeconds
        }
        retryableStatusCodes
        apiKeyStrategy
        apiKeyRoundRobinSwitchAfter
        retryableErrorPatterns {
          pattern
          regex
        }
        maxSingleChannelRetries
        modelProtocols {
          model
          apiFormats
          enabled
        }
        providerQuota {
          commandCode {
            authCookie
          }
          ollama {
            authCookie
          }
        }
        commandCodeCompatibility {
          enabled
          models
        }
      }
      orderingWeight
      errorMessage
      remark
      defaultEndpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
      endpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
  }
`;

const UPDATE_CHANNEL_MUTATION = `${CHANNEL_FIELDS_FRAGMENT}
  mutation UpdateChannel($id: ID!, $input: UpdateChannelInput!) {
    updateChannel(id: $id, input: $input) {
      ...ChannelMutationFields
    }
  }
`;

// Server-side settings patch: absent fields keep their stored values, so the
// caller does not need to refetch and re-submit the whole settings object.
const UPDATE_CHANNEL_SETTINGS_MUTATION = `${CHANNEL_FIELDS_FRAGMENT}
  mutation UpdateChannelSettings($id: ID!, $input: UpdateChannelSettingsInput!) {
    updateChannelSettings(id: $id, input: $input) {
      ...ChannelMutationFields
    }
  }
`;

const UPDATE_CHANNEL_STATUS_MUTATION = `
  mutation UpdateChannelStatus($id: ID!, $status: ChannelStatus!) {
    updateChannelStatus(id: $id, status: $status) {
      id
      status
    }
  }
`;

const BULK_ARCHIVE_CHANNELS_MUTATION = `
  mutation BulkArchiveChannels($ids: [ID!]!) {
    bulkArchiveChannels(ids: $ids)
  }
`;

const BULK_DISABLE_CHANNELS_MUTATION = `
  mutation BulkDisableChannels($ids: [ID!]!) {
    bulkDisableChannels(ids: $ids)
  }
`;

const BULK_ENABLE_CHANNELS_MUTATION = `
  mutation BulkEnableChannels($ids: [ID!]!) {
    bulkEnableChannels(ids: $ids)
  }
`;

const BULK_RECOVER_CHANNELS_MUTATION = `
  mutation BulkRecoverChannels($ids: [ID!]!) {
    bulkRecoverChannels(ids: $ids)
  }
`;

const DELETE_CHANNEL_MUTATION = `
  mutation DeleteChannel($id: ID!) {
    deleteChannel(id: $id)
  }
`;

const BULK_DELETE_CHANNELS_MUTATION = `
  mutation BulkDeleteChannels($ids: [ID!]!) {
    bulkDeleteChannels(ids: $ids)
  }
`;

const BULK_MANAGE_CHANNEL_TAGS_MUTATION = `
  mutation BulkManageChannelTags($ids: [ID!]!, $addTags: [String!]!, $removeTags: [String!]!) {
    bulkManageChannelTags(ids: $ids, addTags: $addTags, removeTags: $removeTags)
  }
`;

const SAVE_CHANNEL_ENDPOINTS_MUTATION = `
  mutation SaveChannelEndpoints($input: SaveChannelEndpointsInput!) {
    saveChannelEndpoints(input: $input) {
      id
      type
      name
      defaultEndpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
      endpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
    }
  }
`;

const TEST_CHANNEL_MUTATION = `
  mutation TestChannel($input: TestChannelInput!) {
    testChannel(input: $input) {
      latency
      success
      error
      message
    }
  }
`;

const DETECT_CHANNEL_ENDPOINTS_MUTATION = `
  mutation DetectChannelEndpoints($input: DetectChannelEndpointsInput!) {
    detectChannelEndpoints(input: $input) {
      endpoints {
        apiFormat
        supported
        statusCode
        reason
      }
    }
  }
`;

const TEST_CHANNEL_API_KEYS_MUTATION = `
  mutation TestChannelAPIKeys($channelID: ID!, $modelID: String) {
    testChannelAPIKeys(channelID: $channelID, modelID: $modelID) {
      channelID
      total
      successCount
      failedCount
      results {
        keyPrefix
        success
        latency
        error
        disabled
      }
    }
  }
`;

const TEST_CHANNEL_API_KEY_MUTATION = `
  mutation TestChannelAPIKey($channelID: ID!, $key: String!, $modelID: String) {
    testChannelAPIKey(channelID: $channelID, key: $key, modelID: $modelID) {
      keyPrefix
      success
      latency
      error
      disabled
    }
  }
`;

const BULK_IMPORT_CHANNELS_MUTATION = `
  mutation BulkImportChannels($input: BulkImportChannelsInput!) {
    bulkImportChannels(input: $input) {
      success
      created
      failed
      errors
      channels {
        id
        createdAt
        updatedAt
        type
        baseURL
        name
        status
          supportedModels
        autoSyncSupportedModels
        autoSyncModelPattern
        manualModels
        tags
        defaultTestModel
        defaultEndpoints {
          apiFormat
          path
          baseURL
          transport
          handshakeTimeoutMs
        }
        endpoints {
          apiFormat
          path
          baseURL
          transport
          handshakeTimeoutMs
        }
        settings {
        realtime { enabled protocol baseURL path handshakeTimeoutMs clientEventsPerSecond }
          extraModelPrefix
          modelMappings {
            from
            to
          }
          autoTrimedModelPrefixes
          hideOriginalModels
          hideMappedModels
          lowercaseModelId
          syncModelPrices
          quotaRoutingMode
          transformOptions {
            forceArrayInstructions
            forceArrayInputs
            forceArrayStop
            replaceDeveloperRoleWithSystem
            reasoningEffortMapping { from to }
            maxImages
            imagePruneBatchSize
          }
          passThroughUserAgent
          preferResponsesWebSocket
          passThroughBody
          responseTimeout {
            mode
            streamFirstEventTimeoutSeconds
            nonStreamResponseTimeoutSeconds
          }
          retryableStatusCodes
          apiKeyStrategy
          apiKeyRoundRobinSwitchAfter
          retryableErrorPatterns {
            pattern
            regex
          }
          maxSingleChannelRetries
          modelProtocols {
            model
            apiFormats
            enabled
          }
          providerQuota {
            commandCode {
              authCookie
            }
            ollama {
              authCookie
            }
          }
          commandCodeCompatibility {
            enabled
            models
          }
        }
      }
    }
  }
`;

// Channel API Key Management Mutations
const DISABLE_CHANNEL_API_KEY_MUTATION = `
  mutation DisableChannelAPIKey($channelID: ID!, $key: String!) {
    disableChannelAPIKey(channelID: $channelID, key: $key)
  }
`;

const ENABLE_CHANNEL_API_KEY_MUTATION = `
  mutation EnableChannelAPIKey($channelID: ID!, $key: String!) {
    enableChannelAPIKey(channelID: $channelID, key: $key)
  }
`;

const ENABLE_ALL_CHANNEL_API_KEYS_MUTATION = `
  mutation EnableAllChannelAPIKeys($channelID: ID!) {
    enableAllChannelAPIKeys(channelID: $channelID)
  }
`;

const ENABLE_SELECTED_CHANNEL_API_KEYS_MUTATION = `
  mutation EnableSelectedChannelAPIKeys($channelID: ID!, $keys: [String!]!) {
    enableSelectedChannelAPIKeys(channelID: $channelID, keys: $keys)
  }
`;

const DELETE_DISABLED_CHANNEL_API_KEYS_MUTATION = `
  mutation DeleteDisabledChannelAPIKeys($channelID: ID!, $keys: [String!]!) {
    deleteDisabledChannelAPIKeys(channelID: $channelID, keys: $keys) {
      success
      message
    }
  }
`;

const GET_CHANNEL_DISABLED_API_KEYS_QUERY = `
  query GetChannelDisabledAPIKeys($id: ID!) {
    node(id: $id) {
      ... on Channel {
        id
        disabledAPIKeys {
          key
          disabledAt
          errorCode
          reason
          expiresAt
          quotaDisabled
        }
      }
    }
  }
`;

const GET_CHANNEL_MODEL_PRICES_QUERY = `
  query GetChannelModelPrices($id: ID!) {
    node(id: $id) {
    ... on Channel {
      id
      channelModelPrices {
        id
        modelID
        price {
          items {
            itemCode
            pricing {
              mode
              flatFee
              usagePerUnit
              usageTiered {
                tiers {
                  upTo
                  pricePerUnit
                }
              }
            }
            promptWriteCacheVariants {
              variantCode
              pricing {
                mode
                flatFee
                usagePerUnit
                usageTiered {
                  tiers {
                    upTo
                    pricePerUnit
                  }
                }
              }
            }
          }
          schedule {
            timezone
            overrides {
              name
              priority
              when {
                dailyTime {
                  start
                  end
                }
                weekdays
                dateRange {
                  start
                  end
                }
              }
              items {
                itemCode
                pricing {
                  mode
                  flatFee
                  usagePerUnit
                  usageTiered {
                    tiers {
                      upTo
                      pricePerUnit
                    }
                  }
                }
              }
            }
          }
        }
      }
    }
  }
}
`;

const SAVE_CHANNEL_MODEL_PRICES_MUTATION = `
  mutation SaveChannelModelPrices($channelId: ID!, $input: [SaveChannelModelPriceInput!]!) {
    saveChannelModelPrices(channelId: $channelId, input: $input) {
      id
      modelID
      price {
        items {
          itemCode
          pricing {
            mode
            flatFee
            usagePerUnit
            usageTiered {
              tiers {
                upTo
                pricePerUnit
              }
            }
          }
          promptWriteCacheVariants {
            variantCode
            pricing {
              mode
              flatFee
              usagePerUnit
              usageTiered {
                tiers {
                  upTo
                  pricePerUnit
                }
              }
            }
          }
        }
      }
    }
  }
`;

const BULK_UPDATE_CHANNEL_ORDERING_MUTATION = `
  mutation BulkUpdateChannelOrdering($input: BulkUpdateChannelOrderingInput!) {
    bulkUpdateChannelOrdering(input: $input) {
      success
      updated
      channels {
        id
        createdAt
        updatedAt
        type
        baseURL
        name
        status
        supportedModels
        autoSyncSupportedModels
        manualModels
        defaultTestModel
        orderingWeight
        defaultEndpoints {
          apiFormat
          path
          baseURL
          transport
          handshakeTimeoutMs
        }
        endpoints {
          apiFormat
          path
          baseURL
          transport
          handshakeTimeoutMs
        }
        settings {
        realtime { enabled protocol baseURL path handshakeTimeoutMs clientEventsPerSecond }
          extraModelPrefix
          modelMappings {
            from
            to
          }
          autoTrimedModelPrefixes
          hideOriginalModels
          hideMappedModels
          lowercaseModelId
          syncModelPrices
          quotaRoutingMode
          transformOptions {
            forceArrayInstructions
            forceArrayInputs
            forceArrayStop
            replaceDeveloperRoleWithSystem
            reasoningEffortMapping { from to }
            maxImages
            imagePruneBatchSize
          }
          passThroughUserAgent
          preferResponsesWebSocket
          passThroughBody
          responseTimeout {
            mode
            streamFirstEventTimeoutSeconds
            nonStreamResponseTimeoutSeconds
          }
          retryableStatusCodes
          apiKeyStrategy
          apiKeyRoundRobinSwitchAfter
          retryableErrorPatterns {
            pattern
            regex
          }
          maxSingleChannelRetries
          modelProtocols {
            model
            apiFormats
            enabled
          }
          providerQuota {
            commandCode {
              authCookie
            }
            ollama {
              authCookie
            }
          }
          commandCodeCompatibility {
            enabled
            models
          }
        }
      }
    }
  }
`;

const ALL_CHANNEL_SUMMARYS_QUERY = `
  query GetAllChannelSummarys($includeArchived: Boolean) {
    allChannelSummarys(includeArchived: $includeArchived) {
      id
      name
      type
      status
      baseURL
      orderingWeight
      tags
      settings {
        quotaRoutingMode
        realtime {
          enabled
          protocol
          baseURL
        }
      }
      endpoints {
        apiFormat
        path
        baseURL
        transport
        handshakeTimeoutMs
      }
      allModelEntries {
        requestModel
        actualModel
        source
      }
    }
  }
`;

const CHANNEL_AUTO_DISABLE_COPY_SOURCES_QUERY = `
  query ChannelAutoDisableCopySources {
    allChannelSummarys {
      id
      name
      policies {
        apiKeyAutoDisableMode
        apiKeyAutoDisableRules {
          statusCodes
          keywordPatterns
          times
          action
          disableDurationMinutes
          disableUntilCron
          disableUntilTimezone
        }
        scheduledDisable {
          disableCron
          disableTimezone
          reenableMode
          reenableCron
          reenableTimezone
        }
      }
    }
  }
`;

// Bulk auto-disable actions: write_rules, inherit, off
const BULK_UPDATE_CHANNEL_AUTO_DISABLE_MUTATION = `
  mutation BulkUpdateChannelAutoDisable($input: BulkUpdateChannelAutoDisableInput!) {
    bulkUpdateChannelAutoDisable(input: $input) {
      success
      updated
      channels {
        id
        name
        policies {
          stream
          apiKeyAutoDisableMode
          apiKeyAutoDisableRules {
            statusCodes
            keywordPatterns
            times
            action
            disableDurationMinutes
            disableUntilCron
            disableUntilTimezone
          }
          scheduledDisable {
            disableCron
            disableTimezone
            reenableMode
            reenableCron
            reenableTimezone
          }
        }
      }
    }
  }
`;

const FETCH_MODELS_QUERY = `
  query FetchModels($input: FetchModelsInput!) {
    fetchModels(input: $input) {
      models {
        id
        pricing {
          items {
            itemCode
            pricing {
              mode
              usagePerUnit
            }
            promptWriteCacheVariants {
              variantCode
              pricing {
                mode
                usagePerUnit
              }
            }
          }
        }
      }
      error
      fallback
      fallbackReason
      codexCatalogVersion {
        version
        source
      }
      codexCatalogSkippedReason
    }
  }
`;

const CHANNEL_TYPES_QUERY = `
  query CountChannelsByType($input: CountChannelsByTypeInput!) {
    countChannelsByType(input: $input) {
      type
      count
    }
  }
`;

const ALL_CHANNEL_TAGS_QUERY = `
  query AllChannelTags {
    allChannelTags
  }
`;

const SELECTED_CHANNEL_TAGS_QUERY = `
  query SelectedChannelTags($input: QueryChannelInput!) {
    queryChannels(input: $input) {
      edges {
        node {
          id
          tags
        }
      }
    }
  }
`;

const selectedChannelTagsResponseSchema = z.object({
  queryChannels: z.object({
    edges: z.array(
      z.object({
        node: z.object({
          id: z.string(),
          tags: z.array(z.string()).optional().nullable(),
        }),
      })
    ),
  }),
});

export type ChannelListColumnVisibility = Record<string, boolean>;

export const DEFAULT_CHANNEL_COLUMN_VISIBILITY: ChannelListColumnVisibility = {
  model: false,
  tags: false,
  proxy: false,
  endpointProtocols: true,
};

const channelListColumnVisibilitySchema = z.record(z.string(), z.boolean());

export function parseChannelColumnVisibility(value: unknown): ChannelListColumnVisibility {
  const parsed = channelListColumnVisibilitySchema.safeParse(value);
  return parsed.success ? { ...DEFAULT_CHANNEL_COLUMN_VISIBILITY, ...parsed.data, model: false } : DEFAULT_CHANNEL_COLUMN_VISIBILITY;
}

const CHANNEL_QUERY_FULL_NODE_SELECTION = `
          id
          createdAt
          updatedAt
          type
          baseURL
          name
          status
          policies {
            stream
            apiKeyAutoDisableMode
            apiKeyAutoDisableRules {
              statusCodes
              keywordPatterns
              times
              action
              disableDurationMinutes
              disableUntilCron
              disableUntilTimezone
            }
            scheduledDisable {
              disableCron
              disableTimezone
              reenableMode
              reenableCron
              reenableTimezone
            }
          }
          credentials {
            isOAuth
            apiKey
            apiKeys
            vertexApiKeys {
              projectID
              apiKey
              region
            }
            vertexServiceAccounts {
              credentialRef
              projectID
              region
              jsonData
            }
            gcp {
              region
              projectID
              jsonData
            }
          }
          supportedModels
          autoSyncSupportedModels
          autoSyncModelPattern
          manualModels
          tags
          defaultTestModel
          settings {
        realtime { enabled protocol baseURL path handshakeTimeoutMs clientEventsPerSecond }
            extraModelPrefix
            modelMappings {
              from
              to
            }
            autoTrimedModelPrefixes
            hideOriginalModels
            hideMappedModels
            lowercaseModelId
            syncModelPrices
            quotaRoutingMode
            bodyOverrideOperations {
              op
              path
              from
              to
              value
              condition
              match {
                path
                eq
              }
              index
              splat
            }
            headerOverrideOperations {
              op
              path
              from
              to
              value
              condition
              match {
                path
                eq
              }
              index
              splat
            }
            proxy {
              type
              url
              username
              password
              disableConnectionReuse
            }
            transformOptions {
              forceArrayInstructions
              forceArrayInputs
              forceArrayStop
              replaceDeveloperRoleWithSystem
              reasoningEffortMapping { from to }
              maxImages
              imagePruneBatchSize
            }
            passThroughUserAgent
            preferResponsesWebSocket
            passThroughBody
            responseTimeout {
              mode
              streamFirstEventTimeoutSeconds
              nonStreamResponseTimeoutSeconds
            }
            rateLimit {
              rpm
              tpm
              maxConcurrent
              queueSize
              queueTimeoutMs
            }
            retryableStatusCodes
            apiKeyStrategy
            apiKeyRoundRobinSwitchAfter
            retryableErrorPatterns {
              pattern
              regex
            }
            maxSingleChannelRetries
            modelProtocols {
              model
              apiFormats
              enabled
            }
            providerQuota {
              commandCode {
                authCookie
              }
              ollama {
                authCookie
              }
            }
            commandCodeCompatibility {
              enabled
              models
            }
          }
          orderingWeight
          errorMessage
          remark
          defaultEndpoints {
            apiFormat
            path
            baseURL
            transport
            handshakeTimeoutMs
          }
          endpoints {
            apiFormat
            path
            baseURL
            transport
            handshakeTimeoutMs
          }
          disabledAPIKeys {
            key
            disabledAt
            errorCode
            reason
            expiresAt
            quotaDisabled
          }
          liveLimiterStats {
            inFlight
            waiting
            capacity
            queueSize
          }
          providerQuotaStatus {
            status
            nextResetAt
            ready
            quotaData
            providerType
            accountKey
          }
`;

const CHANNEL_QUERY_LIST_NODE_BASE_SELECTION = `
           id
          createdAt
          updatedAt
          type
          baseURL
          name
          status
          defaultTestModel
          errorMessage
          disabledAPIKeys {
            key
            disabledAt
            errorCode
            reason
            expiresAt
            quotaDisabled
           }
`;

const CHANNEL_QUERY_ROUTING_STATUS_SELECTION = `
           settings {
        realtime { enabled protocol baseURL path handshakeTimeoutMs clientEventsPerSecond }
             quotaRoutingMode
             syncModelPrices
             commandCodeCompatibility {
               enabled
               models
             }
           }
           providerQuotaStatus {
             status
             ready
             quotaData
             providerType
           }
`;

const CHANNEL_QUERY_SUPPORTED_MODELS_SELECTION = `
          supportedModels
`;

const CHANNEL_QUERY_TAGS_SELECTION = `
          tags
`;

const CHANNEL_QUERY_PROXY_SELECTION = `
          settings {
        realtime { enabled protocol baseURL path handshakeTimeoutMs clientEventsPerSecond }
            quotaRoutingMode
            syncModelPrices
            proxy {
              type
              url
              username
              password
              disableConnectionReuse
            }
          }
`;

const CHANNEL_QUERY_ORDERING_WEIGHT_SELECTION = `
          orderingWeight
`;

const CHANNEL_QUERY_HEALTH_SELECTION = `
          liveLimiterStats {
            inFlight
            waiting
            capacity
            queueSize
          }
`;

const CHANNEL_QUERY_QUOTA_SELECTION = `
          providerQuotaStatus {
            status
            nextResetAt
            ready
            quotaData
            providerType
            accountKey
          }
`;

const CHANNEL_QUERY_ENDPOINTS_SELECTION = `
          defaultEndpoints {
            apiFormat
            path
            baseURL
            transport
            handshakeTimeoutMs
          }
          endpoints {
            apiFormat
            path
            baseURL
            transport
            handshakeTimeoutMs
          }
`;

function isChannelColumnVisible(columnVisibility: ChannelListColumnVisibility | undefined, columnID: string): boolean {
  return columnVisibility?.[columnID] !== false;
}

export function buildQueryChannelsQuery(columnVisibility?: ChannelListColumnVisibility, options?: { full?: boolean }): string {
  const nodeSelection = options?.full
    ? CHANNEL_QUERY_FULL_NODE_SELECTION
    : [
        CHANNEL_QUERY_LIST_NODE_BASE_SELECTION,
        CHANNEL_QUERY_ROUTING_STATUS_SELECTION,
        isChannelColumnVisible(columnVisibility, 'supportedModels') ? CHANNEL_QUERY_SUPPORTED_MODELS_SELECTION : '',
        isChannelColumnVisible(columnVisibility, 'tags') ? CHANNEL_QUERY_TAGS_SELECTION : '',
        isChannelColumnVisible(columnVisibility, 'proxy') ? CHANNEL_QUERY_PROXY_SELECTION : '',
        isChannelColumnVisible(columnVisibility, 'orderingWeight') ? CHANNEL_QUERY_ORDERING_WEIGHT_SELECTION : '',
        isChannelColumnVisible(columnVisibility, 'health') ? CHANNEL_QUERY_HEALTH_SELECTION : '',
        isChannelColumnVisible(columnVisibility, 'quota') ? CHANNEL_QUERY_QUOTA_SELECTION : '',
        isChannelColumnVisible(columnVisibility, 'endpointProtocols') ? CHANNEL_QUERY_ENDPOINTS_SELECTION : '',
      ].join('');

  return `
  query QueryChannels($input: QueryChannelInput!) {
    queryChannels(input: $input) {
      edges {
        node {
${nodeSelection}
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
`;
}

// Retain a full-field document for callers that do not have column state yet.
const QUERY_CHANNELS_QUERY = buildQueryChannelsQuery(undefined, { full: true });

export function useChannelModelPrices(channelId: string) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();

  return useQuery({
    queryKey: ['channelModelPrices', channelId],
    queryFn: async () => {
      try {
        const data = await graphqlRequest<{ node: { channelModelPrices: ChannelModelPrice[] } }>(GET_CHANNEL_MODEL_PRICES_QUERY, {
          id: channelId,
        });
        const node = data.node as { channelModelPrices: ChannelModelPrice[] };
        return (node?.channelModelPrices || []).map((p) => channelModelPriceSchema.parse(p));
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    enabled: !!channelId,
  });
}

export function useSaveChannelModelPrices() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ channelId, input }: { channelId: string; input: SaveChannelModelPriceInput[] }) => {
      try {
        const data = await graphqlRequest<{ saveChannelModelPrices: ChannelModelPrice[] }>(SAVE_CHANNEL_MODEL_PRICES_MUTATION, {
          channelId,
          input,
        });
        return data.saveChannelModelPrices.map((p) => channelModelPriceSchema.parse(p));
      } catch (error) {
        handleError(error, { context: 'Save Channel Model Prices' });
        throw error;
      }
    },
    onSuccess: (_, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channelModelPrices', variables.channelId] });
      toast.success(t('channels.messages.savePricesSuccess'));
    },
  });
}

// Use this hook to query channels with pagination and filtering
export type ChannelOrderField = 'CREATED_AT' | 'UPDATED_AT' | 'ORDERING_WEIGHT' | 'NAME' | 'STATUS' | 'TYPE';

export function useQueryChannels(
  variables?: {
    first?: number;
    after?: string;
    before?: string;
    last?: number;
    where?: Record<string, unknown>;
    orderBy?: {
      field: ChannelOrderField;
      direction: 'ASC' | 'DESC';
    };
    hasTag?: string;
    model?: string;
    columnVisibility?: ChannelListColumnVisibility;
  },
  options?: {
    disableAutoFetch?: boolean;
  }
) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();
  const { columnVisibility, ...queryInput } = variables ?? {};
  const query = buildQueryChannelsQuery(columnVisibility);
  const columnVisibilityKey = JSON.stringify(columnVisibility ?? {});

  const result = useQuery({
    enabled: !options?.disableAutoFetch,
    queryKey: [
      'channels',
      query,
      queryInput,
      variables?.where,
      variables?.orderBy?.field,
      variables?.orderBy?.direction,
      variables?.hasTag,
      variables?.model,
      variables?.first,
      variables?.last,
      variables?.after,
      variables?.before,
      columnVisibilityKey,
    ],
    queryFn: async () => {
      const data = await graphqlRequest<{ queryChannels: ChannelConnection }>(query, { input: queryInput });
      return channelConnectionSchema.parse(data?.queryChannels);
    },
    // Poll so the live limiter snapshot (in-flight / queue) stays roughly fresh.
    // 5s is light traffic; pause when the tab is hidden.
    refetchInterval: 5000,
    refetchIntervalInBackground: false,
    // Keep showing the previous data while a refetch is in-flight or fails,
    // so the component never renders with data = undefined and crashes.
    placeholderData: keepPreviousData,
  });

  useEffect(() => {
    if (shouldNotifyChannelQueryError(result.error, result.data !== undefined, result.isPlaceholderData)) {
      handleError(result.error, t('common.errors.internalServerError'));
    }
  }, [handleError, result.data, result.error, result.isPlaceholderData, t]);

  return result;
}

export function useChannelDetails(channelID?: string, options?: { enabled?: boolean }) {
  return useQuery({
    queryKey: ['channel', channelID],
    queryFn: () => fetchLatestChannel(channelID as string),
    enabled: Boolean(channelID) && (options?.enabled ?? true),
    staleTime: 0,
  });
}

export function useAllChannelNames(options?: { enabled?: boolean }) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();

  return useQuery({
    enabled: options?.enabled ?? true,
    queryKey: ['channels', 'names'],
    queryFn: async () => {
      try {
        const names: string[] = [];
        let after: string | undefined;

        for (;;) {
          const data = await graphqlRequest<{ queryChannels: unknown }>(QUERY_CHANNEL_NAMES_QUERY, {
            input: {
              first: 200,
              after,
              where: {
                statusIn: ['enabled', 'disabled', 'archived'],
              },
            },
          });

          const parsed = channelNamesConnectionSchema.parse(data?.queryChannels);
          names.push(...parsed.edges.map((e) => e.node.name));

          if (!parsed.pageInfo.hasNextPage || !parsed.pageInfo.endCursor) {
            break;
          }

          after = parsed.pageInfo.endCursor;
        }

        return names;
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    staleTime: 5 * 60 * 1000, // 5 minutes
  });
}

// Mutation hooks
export function useCreateChannel() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (input: CreateChannelInput) => {
      const data = await graphqlRequest<{ createChannel: Channel }>(CREATE_CHANNEL_MUTATION, { input });
      return channelSchema.parse(data.createChannel);
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      toast.success(t('channels.messages.createSuccess'));
    },
    onError: (error) => {
      handleError(error, { context: t('channels.dialogs.create.title') });
    },
  });
}

export function useDuplicateChannel() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ sourceID, input }: { sourceID: string; input: CreateChannelInput }) => {
      const data = await graphqlRequest<{ duplicateChannel: Channel }>(DUPLICATE_CHANNEL_MUTATION, { sourceID, input });
      return channelSchema.parse(data.duplicateChannel);
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      toast.success(t('common.success.duplicated'));
    },
    onError: (error) => {
      handleError(error, { context: t('common.actions.duplicate') });
    },
  });
}

export interface BulkCreateChannelsInput {
  type: string;
  name: string;
  baseURL?: string;
  tags?: string[];
  apiKeys: string[];
  supportedModels: string[];
  autoSyncSupportedModels?: boolean;
  defaultTestModel: string;
  settings?: ChannelSettings;
  policies?: ChannelPolicies;
  orderingWeight?: number;
  remark?: string;
}

export function useBulkCreateChannels() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (input: BulkCreateChannelsInput) => {
      try {
        const data = await graphqlRequest<{ bulkCreateChannels: Channel[] }>(BULK_CREATE_CHANNELS_MUTATION, { input });
        return data.bulkCreateChannels.map((ch) => channelSchema.parse(ch));
      } catch (error) {
        handleError(error, { context: 'Batch Create Channels' });
        throw error;
      }
    },
    onSuccess: (channels) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      toast.success(t('channels.messages.batchCreateSuccess', { count: channels.length }));
    },
  });
}

async function updateChannelRequest(id: string, input: UpdateChannelInput): Promise<Channel> {
  const data = await graphqlRequest<{ updateChannel: Channel }>(UPDATE_CHANNEL_MUTATION, { id, input });
  return channelSchema.parse(data.updateChannel);
}

async function updateChannelSettingsRequest(id: string, patch: Partial<ChannelSettings>): Promise<Channel> {
  const data = await graphqlRequest<{ updateChannelSettings: Channel }>(UPDATE_CHANNEL_SETTINGS_MUTATION, {
    id,
    input: patch,
  });
  return channelSchema.parse(data.updateChannelSettings);
}

async function fetchLatestChannel(channelID: string): Promise<Channel> {
  const data = await graphqlRequest<{ queryChannels: ChannelConnection }>(QUERY_CHANNELS_QUERY, {
    input: {
      first: 1,
      where: { id: channelID },
    },
  });
  const channels = channelConnectionSchema.parse(data.queryChannels);
  const channel = channels.edges[0]?.node;
  if (!channel) {
    throw new Error(`Channel ${channelID} was not found`);
  }
  return channel;
}

const channelSettingsUpdateQueues = new Map<string, Promise<void>>();

function enqueueChannelSettingsUpdate<T>(channelID: string, operation: () => Promise<T>): Promise<T> {
  const previous = channelSettingsUpdateQueues.get(channelID) ?? Promise.resolve();
  let release: () => void = () => {};
  const completion = new Promise<void>((resolve) => {
    release = resolve;
  });
  channelSettingsUpdateQueues.set(channelID, completion);

  const queued = previous.then(operation);
  return queued.finally(() => {
    release();
    if (channelSettingsUpdateQueues.get(channelID) === completion) {
      channelSettingsUpdateQueues.delete(channelID);
    }
  });
}

export function useUpdateChannel() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ id, input }: { id: string; input: UpdateChannelInput }) => {
      return updateChannelRequest(id, input);
    },
    onSuccess: (data) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['channel', data.id] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      toast.success(t('channels.messages.updateSuccess'));
    },
    onError: (error) => {
      handleError(error, { context: t('channels.dialogs.edit.title') });
    },
  });
}

export interface UpdateChannelSettingsMutationInput {
  id: string;
  patch: Partial<ChannelSettings>;
  input?: Omit<UpdateChannelInput, 'settings'>;
}

/**
 * Updates one settings patch against the latest server snapshot. Mutations for
 * the same channel are serialized so a stale dialog cannot overwrite a patch
 * that was committed immediately before it.
 *
 * Without other channel fields, the patch is sent to the server-side
 * updateChannelSettings mutation, which merges it onto the stored settings
 * under an expected-version guard: no refetch round trip, no risk of a stale
 * client snapshot wiping settings the caller did not touch, and concurrent
 * settings-only edits no longer replace each other. When other channel
 * fields are included, they must be committed atomically with the settings
 * patch (e.g. endpoints together with model protocol overrides), so the
 * combined update goes through updateChannel with a client-side merge onto
 * the latest snapshot. Patches that carry an explicit null meant to clear a
 * stored value also take that path: the GraphQL patch input cannot
 * distinguish null from absence, so the null clear must be applied by the
 * client-side merge.
 */
export function useUpdateChannelSettings() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: ({ id, patch, input }: UpdateChannelSettingsMutationInput) =>
      enqueueChannelSettingsUpdate(id, async () => {
        // Settings-only edits go through the server-side patch mutation, which
        // merges under an expected-version guard and retries on conflict. An
        // input object with no channel fields (callers may pass an empty
        // object after pruning fields) is settings-only too.
        const hasChannelFields = Object.values(input ?? {}).some((value) => value !== undefined);
        // The GraphQL patch input cannot distinguish an explicit null from an
        // absent field, so patches that use null to clear a stored value
        // (e.g. rateLimit: null, providerQuota: null) must keep the
        // clear-capable full-update path, where the client-side merge applies
        // the null.
        const hasExplicitNullClear = Object.values(patch ?? {}).some((value) => value === null);
        if (!hasChannelFields && !hasExplicitNullClear) {
          return updateChannelSettingsRequest(id, patch);
        }

        const latest = await fetchLatestChannel(id);
        return updateChannelRequest(id, {
          ...input!,
          settings: mergeChannelSettingsForUpdate(latest.settings, patch),
        });
      }),
    onSuccess: (data) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['channel', data.id] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      queryClient.invalidateQueries({ queryKey: ['provider-quotas'] });
    },
    onError: (error) => {
      handleError(error, { context: t('channels.dialogs.edit.title') });
    },
  });
}

export interface SaveChannelEndpointsInput {
  channelID: string;
  endpoints: Array<{ apiFormat: string; path?: string; baseURL?: string; transport?: string; handshakeTimeoutMs?: number | null }>;
}

export function useSaveChannelEndpoints() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (input: SaveChannelEndpointsInput) => {
      const data = await graphqlRequest<{ saveChannelEndpoints: Channel }>(SAVE_CHANNEL_ENDPOINTS_MUTATION, { input });
      return channelEndpointsResponseSchema.parse(data.saveChannelEndpoints);
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      queryClient.invalidateQueries({ queryKey: ['channel', variables.channelID] });
      toast.success(t('channels.messages.updateSuccess'));
    },
    onError: (error) => {
      handleError(error, { context: t('channels.dialogs.edit.title') });
    },
  });
}

export interface DetectChannelEndpointsInput {
  channelID: string;
  model?: string;
}

/**
 * Probes a channel upstream for the relay protocols it exposes. This is a
 * read-only detection: nothing is persisted until the caller saves the
 * detected endpoints.
 */
export function useDetectChannelEndpoints() {
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (input: DetectChannelEndpointsInput) => {
      const data = await graphqlRequest<{ detectChannelEndpoints: { endpoints: DetectedChannelEndpoint[] } }>(
        DETECT_CHANNEL_ENDPOINTS_MUTATION,
        { input }
      );

      return (data.detectChannelEndpoints?.endpoints ?? []).map((endpoint) => detectedChannelEndpointSchema.parse(endpoint));
    },
    onError: (error) => {
      handleError(error, { context: t('channels.endpoints.detect.title') });
    },
  });
}

export function useClearChannelErrorMessage() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ id }: { id: string }) => {
      try {
        const data = await graphqlRequest<{ updateChannel: Channel }>(UPDATE_CHANNEL_MUTATION, {
          id,
          input: { clearErrorMessage: true },
        });
        return channelSchema.parse(data.updateChannel);
      } catch (error) {
        handleError(error, { context: 'Clear Channel Error' });
        throw error;
      }
    },
    onSuccess: (data) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['channel', data.id] });
      queryClient.invalidateQueries({ queryKey: ['errorChannelsCount'] });
      toast.success(t('channels.messages.errorResolvedSuccess'));
    },
  });
}

export function useUpdateChannelStatus() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ id, status }: { id: string; status: 'enabled' | 'disabled' | 'archived' }) => {
      try {
        const data = await graphqlRequest<{ updateChannelStatus: boolean }>(UPDATE_CHANNEL_STATUS_MUTATION, {
          id,
          status,
        });
        return data.updateChannelStatus;
      } catch (error) {
        handleError(error, { context: 'Update Channel Status' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      queryClient.invalidateQueries({ queryKey: ['channelTypes'] });
      const statusText =
        variables.status === 'enabled'
          ? t('channels.status.enabled')
          : variables.status === 'archived'
            ? t('channels.status.archived')
            : t('channels.status.disabled');

      const messageKey = variables.status === 'archived' ? 'channels.messages.archiveSuccess' : 'channels.messages.statusUpdateSuccess';

      toast.success(variables.status === 'archived' ? t(messageKey) : t(messageKey, { status: statusText }));
    },
  });
}

export function useBulkArchiveChannels() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (ids: string[]) => {
      try {
        const data = await graphqlRequest<{ bulkArchiveChannels: boolean }>(BULK_ARCHIVE_CHANNELS_MUTATION, { ids });
        return data.bulkArchiveChannels;
      } catch (error) {
        handleError(error, { context: 'Bulk Archive Channels' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      queryClient.invalidateQueries({ queryKey: ['channelTypes'] });
      toast.success(t('channels.messages.bulkArchiveSuccess', { count: variables.length }));
    },
  });
}

export function useBulkDisableChannels() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (ids: string[]) => {
      try {
        const data = await graphqlRequest<{ bulkDisableChannels: boolean }>(BULK_DISABLE_CHANNELS_MUTATION, { ids });
        return data.bulkDisableChannels;
      } catch (error) {
        handleError(error, { context: 'Bulk Disable Channels' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      queryClient.invalidateQueries({ queryKey: ['channelTypes'] });
      toast.success(t('channels.messages.bulkDisableSuccess', { count: variables.length }));
    },
  });
}

export function useBulkEnableChannels() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (ids: string[]) => {
      try {
        const data = await graphqlRequest<{ bulkEnableChannels: boolean }>(BULK_ENABLE_CHANNELS_MUTATION, { ids });
        return data.bulkEnableChannels;
      } catch (error) {
        handleError(error, { context: 'Bulk Enable Channels' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      queryClient.invalidateQueries({ queryKey: ['channelTypes'] });
      toast.success(t('channels.messages.bulkEnableSuccess', { count: variables.length }));
    },
  });
}

export function useBulkRecoverChannels() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (ids: string[]) => {
      try {
        const data = await graphqlRequest<{ bulkRecoverChannels: boolean }>(BULK_RECOVER_CHANNELS_MUTATION, { ids });
        return data.bulkRecoverChannels;
      } catch (error) {
        handleError(error, { context: 'Bulk Recover Channels' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      queryClient.invalidateQueries({ queryKey: ['channelTypes'] });
      queryClient.invalidateQueries({ queryKey: ['errorChannelsCount'] });
      toast.success(t('channels.messages.bulkRecoverSuccess', { count: variables.length }));
    },
  });
}

export function useDeleteChannel() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (id: string) => {
      try {
        const data = await graphqlRequest<{ deleteChannel: boolean }>(DELETE_CHANNEL_MUTATION, { id });
        return data.deleteChannel;
      } catch (error) {
        handleError(error, { context: 'Delete Channel' });
        throw error;
      }
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      toast.success(t('channels.messages.deleteSuccess'));
    },
  });
}

export function useBulkDeleteChannels() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (ids: string[]) => {
      try {
        const data = await graphqlRequest<{ bulkDeleteChannels: boolean }>(BULK_DELETE_CHANNELS_MUTATION, { ids });
        return data.bulkDeleteChannels;
      } catch (error) {
        handleError(error, { context: 'Bulk Delete Channels' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      toast.success(t('channels.messages.bulkDeleteSuccess', { count: variables.length }));
    },
  });
}

export function useBulkManageChannelTags() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ ids, addTags, removeTags }: { ids: string[]; addTags: string[]; removeTags: string[] }) => {
      try {
        const data = await graphqlRequest<{ bulkManageChannelTags: boolean }>(BULK_MANAGE_CHANNEL_TAGS_MUTATION, {
          ids,
          addTags,
          removeTags,
        });
        return data.bulkManageChannelTags;
      } catch (error) {
        handleError(error, { context: 'Bulk Manage Channel Tags' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelTags'] });
      queryClient.invalidateQueries({ queryKey: ['selectedChannelTags'] });
      toast.success(t('channels.messages.bulkManageTagsSuccess', { count: variables.ids.length }));
    },
    onError: () => {
      queryClient.invalidateQueries({ queryKey: ['selectedChannelTags'] });
    },
  });
}

export function useTestChannel(options?: { silent?: boolean }) {
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();
  const silent = options?.silent ?? false;

  return useMutation({
    // prettier-ignore
    mutationFn: async ({
      channelID,
      modelID,
      proxy,
    }: {
      channelID: string;
      modelID?: string;
      proxy?: ProxyConfig;
    }) => {
      try {
        const data = await graphqlRequest<{
          testChannel: {
            latency: number;
            success: boolean;
            message?: string | null;
            error?: string | null;
          };
        }>(TEST_CHANNEL_MUTATION, { input: { channelID, modelID, proxy } });
        return data.testChannel;
      } catch (error) {
        if (!silent) {
          handleError(error, { context: 'Test Channel' });
        }
        throw error;
      }
    },
    onSuccess: (data) => {
      if (silent) {
        return;
      }

      if (data.success) {
        toast.success(t('channels.messages.testSuccess', { latency: data.latency.toFixed(2) }));
      } else {
        // Handle case where GraphQL request succeeds but test fails
        const errorMsg = data.error || t('common.errors.internalServerError');
        toast.error(errorMsg);
      }
    },
  });
}

export function useTestChannelAPIKeys(options?: { silent?: boolean }) {
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();
  const silent = options?.silent ?? false;

  return useMutation({
    mutationFn: async ({ channelID, modelID }: { channelID: string; modelID?: string }) => {
      try {
        const data = await graphqlRequest<{ testChannelAPIKeys: TestChannelAPIKeysPayload }>(TEST_CHANNEL_API_KEYS_MUTATION, {
          channelID,
          modelID,
        });
        return testChannelAPIKeysPayloadSchema.parse(data.testChannelAPIKeys);
      } catch (error) {
        if (!silent) {
          handleError(error, { context: 'Test Channel API Keys' });
        }
        throw error;
      }
    },
    onSuccess: (data) => {
      if (silent) {
        return;
      }

      if (data.failedCount === 0) {
        toast.success(t('channels.dialogs.testAPIKeys.successSummary', { success: data.successCount, total: data.total }));
        return;
      }

      toast.error(t('channels.dialogs.testAPIKeys.successSummary', { success: data.successCount, total: data.total }));
    },
  });
}

export function useTestChannelAPIKey() {
  return useMutation({
    mutationFn: async ({ channelID, key, modelID }: { channelID: string; key: string; modelID?: string }) => {
      const data = await graphqlRequest<{ testChannelAPIKey: TestAPIKeyResult }>(TEST_CHANNEL_API_KEY_MUTATION, {
        channelID,
        key,
        modelID,
      });
      return testAPIKeyResultSchema.parse(data.testChannelAPIKey);
    },
  });
}

export function useBulkImportChannels() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (input: BulkImportChannelsInput) => {
      try {
        const data = await graphqlRequest<{ bulkImportChannels: BulkImportChannelsResult }>(BULK_IMPORT_CHANNELS_MUTATION, { input });
        return bulkImportChannelsResultSchema.parse(data.bulkImportChannels);
      } catch (error) {
        handleError(error, { context: 'Bulk Import Channels' });
        throw error;
      }
    },
    onSuccess: (data) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });

      if (data.success) {
        toast.success(
          t('channels.messages.bulkImportSuccess', {
            created: data.created,
          })
        );
      } else {
        toast.error(
          t('channels.messages.bulkImportPartialError', {
            created: data.created,
            failed: data.failed,
          })
        );
      }
    },
  });
}

export function useAllChannelSummarys(projectId?: string | null, options?: { enabled?: boolean; includeArchived?: boolean }) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();

  return useQuery({
    queryKey: ['allChannelSummarys', projectId, options?.includeArchived],
    queryFn: async () => {
      try {
        const headers = projectId ? { 'X-Project-ID': projectId } : undefined;
        const data = await graphqlRequest<{ allChannelSummarys: ChannelSummaryConnection['edges'][number]['node'][] }>(
          ALL_CHANNEL_SUMMARYS_QUERY,
          { includeArchived: options?.includeArchived },
          headers
        );
        return channelSummaryConnectionSchema.parse({
          edges: (data?.allChannelSummarys || []).map((node) => ({ node })),
          totalCount: data?.allChannelSummarys?.length || 0,
        });
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    enabled: options?.enabled !== false,
  });
}

export function useChannelAutoDisableCopySources(options?: { enabled?: boolean }) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();
  const projectId = useSelectedProjectId();

  return useQuery({
    queryKey: ['channelAutoDisableCopySources', projectId],
    queryFn: async () => {
      try {
        const headers = projectId ? { 'X-Project-ID': projectId } : undefined;
        const data = await graphqlRequest<{ allChannelSummarys: ChannelAutoDisableCopySource[] }>(
          CHANNEL_AUTO_DISABLE_COPY_SOURCES_QUERY,
          undefined,
          headers
        );
        return z.array(channelAutoDisableCopySourceSchema).parse(data.allChannelSummarys ?? []);
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    enabled: options?.enabled === true,
  });
}

export function useBulkUpdateChannelAutoDisable() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (input: BulkUpdateChannelAutoDisableInput) => {
      try {
        const data = await graphqlRequest<{ bulkUpdateChannelAutoDisable: BulkUpdateChannelAutoDisablePayload }>(
          BULK_UPDATE_CHANNEL_AUTO_DISABLE_MUTATION,
          { input }
        );
        return bulkUpdateChannelAutoDisablePayloadSchema.parse(data.bulkUpdateChannelAutoDisable);
      } catch (error) {
        handleError(error, { context: 'Bulk Update Channel Auto Disable' });
        throw error;
      }
    },
    onSuccess: (data) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      queryClient.invalidateQueries({ queryKey: ['channelAutoDisableCopySources'] });
      toast.success(t('channels.bulkAutoDisable.success', { count: data.updated }));
    },
  });
}

export function useBulkUpdateChannelOrdering() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (input: BulkUpdateChannelOrderingInput) => {
      try {
        const data = await graphqlRequest<{ bulkUpdateChannelOrdering: BulkUpdateChannelOrderingResult }>(
          BULK_UPDATE_CHANNEL_ORDERING_MUTATION,
          { input }
        );
        return bulkUpdateChannelOrderingResultSchema.parse(data.bulkUpdateChannelOrdering);
      } catch (error) {
        handleError(error, { context: 'Update Channel Ordering' });
        throw error;
      }
    },
    onSuccess: (data) => {
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      toast.success(
        t('channels.messages.orderingUpdateSuccess', {
          updated: data.updated,
        })
      );
    },
  });
}

const SYNC_CHANNEL_MODELS_MUTATION = `
  mutation SyncChannelModels($channelID: ID!, $pattern: String) {
    syncChannelModels(channelID: $channelID, pattern: $pattern) {
      channelID
      supportedModels
      manualModels
      fallback
      codexCatalogVersion {
        version
        source
      }
      codexCatalogSkippedReason
    }
  }
`;

const codexCatalogVersionSchema = z.object({
  version: z.string(),
  source: z.enum(['channel_version', 'channel_user_agent', 'npm', 'cache', 'builtin']),
});

export type CodexCatalogVersion = z.infer<typeof codexCatalogVersionSchema>;

const codexCatalogSkippedReasonSchema = z.enum(['no_credentials', 'unsupported_url']);
export type CodexCatalogSkippedReason = z.infer<typeof codexCatalogSkippedReasonSchema>;

export type ModelCatalogFallbackReason = 'NO_CREDENTIALS' | 'AUTHORIZATION' | 'UNAVAILABLE';

const syncChannelModelsPayloadSchema = z.object({
  channelID: z.string(),
  supportedModels: z.array(z.string()),
  manualModels: z.array(z.string()),
  fallback: z.boolean(),
  codexCatalogVersion: codexCatalogVersionSchema.nullable(),
  codexCatalogSkippedReason: codexCatalogSkippedReasonSchema.nullable(),
});

export function useSyncChannelModels() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ channelID, pattern }: { channelID: string; channelType: string; pattern?: string }) => {
      try {
        const data = await graphqlRequest<{ syncChannelModels: unknown }>(SYNC_CHANNEL_MODELS_MUTATION, { channelID, pattern });
        return syncChannelModelsPayloadSchema.parse(data.syncChannelModels);
      } catch (error) {
        handleError(error, { context: 'Sync Channel Models' });
        throw error;
      }
    },
    onSuccess: ({ fallback, codexCatalogVersion, codexCatalogSkippedReason }, input) => {
      if (fallback && input.channelType === 'claudecode') {
        toast.info(t('channels.messages.claudeCatalogManualSync'));
        return;
      }
      if (codexCatalogSkippedReason) {
        toast.info(t(`channels.messages.codexCatalogSyncSkipped.${codexCatalogSkippedReason}`));
        return;
      }
      if (fallback) {
        toast.warning(t('channels.messages.codexCatalogSyncFallback'));
        return;
      }
      const description = codexCatalogVersion
        ? t('channels.messages.codexCatalogVersion', {
            version: codexCatalogVersion.version,
            source: t(`channels.messages.codexCatalogVersionSources.${codexCatalogVersion.source}`),
          })
        : undefined;
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      queryClient.invalidateQueries({ queryKey: ['allChannelSummarys'] });
      toast.success(t('channels.messages.syncModelsSuccess'), { description });
    },
  });
}

export function useFetchModels() {
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async (input: {
      channelType: string;
      baseURL: string;
      proxy?: ProxyConfig;
      apiKey?: string;
      projectID?: string;
      region?: string;
      channelID?: string;
    }) => {
      try {
        const data = await graphqlRequest<{
          fetchModels: {
            models: Array<{ id: string; pricing?: ModelPrice | null }>;
            error?: string | null;
            fallback: boolean;
            fallbackReason: ModelCatalogFallbackReason | null;
            codexCatalogVersion: CodexCatalogVersion | null;
            codexCatalogSkippedReason: CodexCatalogSkippedReason | null;
          };
        }>(FETCH_MODELS_QUERY, { input });
        return data.fetchModels;
      } catch (error) {
        handleError(error, { context: 'Fetch Models' });
        throw error;
      }
    },
    onSuccess: (data, input) => {
      if (data.error) {
        toast.error(t('common.errors.internalServerError'));
      } else if (!(data.fallback && (input.channelType === 'codex' || input.channelType === 'claudecode'))) {
        const count = data.models.length;
        if (count > 100) {
          toast.success(t('channels.messages.fetchModelsSuccessLarge', { count }));
        } else {
          toast.success(t('channels.messages.fetchModelsSuccess', { count }));
        }
      }
    },
  });
}

export interface ChannelTypeCount {
  type: string;
  count: number;
}

export function useChannelTypes(statusIn?: string[]) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();

  return useQuery({
    queryKey: ['channelTypes', statusIn],
    queryFn: async () => {
      try {
        const input: { statusIn?: string[] } = {};
        if (statusIn && statusIn.length > 0) {
          input.statusIn = statusIn;
        }
        const data = await graphqlRequest<{ countChannelsByType: ChannelTypeCount[] }>(CHANNEL_TYPES_QUERY, { input });
        return data.countChannelsByType || [];
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    staleTime: 5 * 60 * 1000, // 5 minutes
  });
}

const ERROR_CHANNELS_COUNT_QUERY = `
  query GetErrorChannelsCount {
    channels(
      first: 1,
      where: { errorMessageNotNil: true }
    ) {
      totalCount
    }
  }
`;

export function useErrorChannelsCount() {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();

  return useQuery({
    queryKey: ['errorChannelsCount'],
    queryFn: async () => {
      try {
        const data = await graphqlRequest<{ channels: { totalCount: number } }>(ERROR_CHANNELS_COUNT_QUERY);
        return data.channels.totalCount;
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    staleTime: 5 * 60 * 1000, // 5 minutes cache
  });
}

export function useAllChannelTags(projectId?: string | null) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();

  return useQuery({
    queryKey: ['allChannelTags', projectId],
    queryFn: async () => {
      try {
        const headers = projectId ? { 'X-Project-ID': projectId } : undefined;
        const data = await graphqlRequest<{ allChannelTags: string[] }>(ALL_CHANNEL_TAGS_QUERY, undefined, headers);
        return data.allChannelTags || [];
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    staleTime: 5 * 60 * 1000, // 5 minutes
  });
}

export function useSelectedChannelTags(channelIDs: string[], options?: { enabled?: boolean }) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();
  const sortedChannelIDs = [...channelIDs].sort();

  return useQuery({
    queryKey: ['selectedChannelTags', sortedChannelIDs],
    queryFn: async () => {
      try {
        const data = await graphqlRequest<unknown>(SELECTED_CHANNEL_TAGS_QUERY, {
          input: {
            first: sortedChannelIDs.length,
            where: { idIn: sortedChannelIDs },
          },
        });
        const parsed = selectedChannelTagsResponseSchema.parse(data);
        return parsed.queryChannels.edges.map(({ node }) => ({
          id: node.id,
          tags: node.tags ?? [],
        }));
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        throw error;
      }
    },
    enabled: options?.enabled !== false && sortedChannelIDs.length > 0,
  });
}

const CHANNEL_PROBE_DATA_QUERY = `
  query GetChannelProbeData($input: GetChannelProbeDataInput!) {
    channelProbeData(input: $input) {
      channelID
      points {
        timestamp
        totalRequestCount
        successRequestCount
        avgTokensPerSecond
        avgTimeToFirstTokenMs
      }
    }
  }
`;

export function useChannelProbeData(channelIDs: string[], options?: { enabled?: boolean }) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();

  return useQuery({
    queryKey: ['channelProbeData', channelIDs],
    queryFn: async () => {
      try {
        const data = await graphqlRequest<{ channelProbeData: any[] }>(CHANNEL_PROBE_DATA_QUERY, {
          input: { channelIDs },
        });
        return data.channelProbeData || [];
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        return [];
      }
    },
    enabled: channelIDs.length > 0 && options?.enabled !== false,
    staleTime: 1 * 60 * 1000, // 1 minute
  });
}

// Channel Disabled API Keys Hooks
export function useChannelDisabledAPIKeys(channelId: string, options?: { enabled?: boolean }) {
  const { handleError } = useErrorHandler();
  const { t } = useTranslation();

  return useQuery({
    queryKey: ['channelDisabledAPIKeys', channelId],
    queryFn: async () => {
      try {
        const data = await graphqlRequest<{
          node: {
            id: string;
            disabledAPIKeys: Array<{
              key: string;
              disabledAt: string;
              errorCode: number;
              reason?: string | null;
              expiresAt?: string | null;
              quotaDisabled?: boolean;
            }>;
          };
        }>(GET_CHANNEL_DISABLED_API_KEYS_QUERY, { id: channelId });
        return data.node?.disabledAPIKeys || [];
      } catch (error) {
        handleError(error, t('common.errors.internalServerError'));
        return [];
      }
    },
    enabled: !!channelId && options?.enabled !== false,
  });
}

export function useDisableChannelAPIKey() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ channelID, key }: { channelID: string; key: string }) => {
      try {
        const data = await graphqlRequest<{ disableChannelAPIKey: boolean }>(DISABLE_CHANNEL_API_KEY_MUTATION, {
          channelID,
          key,
        });
        return data.disableChannelAPIKey;
      } catch (error) {
        handleError(error, { context: 'Disable Channel API Key' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channelDisabledAPIKeys', variables.channelID] });
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      // Key eligibility feeds the quota popover, so its cache is stale too.
      queryClient.invalidateQueries({ queryKey: ['provider-quotas'] });
      toast.success(t('channels.messages.disableAPIKeySuccess'));
    },
  });
}

export function useEnableChannelAPIKey() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ channelID, key }: { channelID: string; key: string }) => {
      try {
        const data = await graphqlRequest<{ enableChannelAPIKey: boolean }>(ENABLE_CHANNEL_API_KEY_MUTATION, {
          channelID,
          key,
        });
        return data.enableChannelAPIKey;
      } catch (error) {
        handleError(error, { context: 'Enable Channel API Key' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channelDisabledAPIKeys', variables.channelID] });
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      // Key eligibility feeds the quota popover, so its cache is stale too.
      queryClient.invalidateQueries({ queryKey: ['provider-quotas'] });
      toast.success(t('channels.messages.enableAPIKeySuccess'));
    },
  });
}

export function useEnableAllChannelAPIKeys() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ channelID }: { channelID: string }) => {
      try {
        const data = await graphqlRequest<{ enableAllChannelAPIKeys: boolean }>(ENABLE_ALL_CHANNEL_API_KEYS_MUTATION, {
          channelID,
        });
        return data.enableAllChannelAPIKeys;
      } catch (error) {
        handleError(error, { context: 'Enable All Channel API Keys' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channelDisabledAPIKeys', variables.channelID] });
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      // Key eligibility feeds the quota popover, so its cache is stale too.
      queryClient.invalidateQueries({ queryKey: ['provider-quotas'] });
      toast.success(t('channels.messages.enableAllAPIKeysSuccess'));
    },
  });
}

export function useEnableSelectedChannelAPIKeys() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ channelID, keys }: { channelID: string; keys: string[] }) => {
      try {
        const data = await graphqlRequest<{ enableSelectedChannelAPIKeys: boolean }>(ENABLE_SELECTED_CHANNEL_API_KEYS_MUTATION, {
          channelID,
          keys,
        });
        return data.enableSelectedChannelAPIKeys;
      } catch (error) {
        handleError(error, { context: 'Enable Selected API Keys' });
        throw error;
      }
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channelDisabledAPIKeys', variables.channelID] });
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      // Key eligibility feeds the quota popover, so its cache is stale too.
      queryClient.invalidateQueries({ queryKey: ['provider-quotas'] });
      toast.success(t('channels.messages.enableSelectedAPIKeysSuccess'));
    },
  });
}

export function useDeleteDisabledChannelAPIKeys() {
  const queryClient = useQueryClient();
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: async ({ channelID, keys }: { channelID: string; keys: string[] }) => {
      try {
        const data = await graphqlRequest<{ deleteDisabledChannelAPIKeys: { success: boolean; message?: string } }>(
          DELETE_DISABLED_CHANNEL_API_KEYS_MUTATION,
          { channelID, keys }
        );
        return data.deleteDisabledChannelAPIKeys;
      } catch (error) {
        handleError(error, { context: 'Delete Disabled API Keys' });
        throw error;
      }
    },
    onSuccess: (data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['channelDisabledAPIKeys', variables.channelID] });
      queryClient.invalidateQueries({ queryKey: ['channels'] });
      // Key eligibility feeds the quota popover, so its cache is stale too.
      queryClient.invalidateQueries({ queryKey: ['provider-quotas'] });

      // Show appropriate message based on the result
      if (data.message === 'ONE_KEY_PRESERVED') {
        toast.success(t('channels.messages.deleteDisabledAPIKeysPreserved'));
      } else {
        toast.success(t('channels.messages.deleteDisabledAPIKeysSuccess'));
      }
    },
  });
}
