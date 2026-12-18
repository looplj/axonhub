// 职责: 读取和更新系统级 Codex 额度重置兑换策略。
// 关联文件:
//   frontend/src/gql/graphql.ts
//   frontend/src/features/system/components/codex-reset-automation-settings.tsx
//   frontend/src/features/channels/components/codex-reset-automation-policy.tsx
//   frontend/src/locales/en.json
//   frontend/src/locales/zh.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   查询键使用 channels 前缀，让渠道新增、改名和换绑后刷新账号映射。
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { toast } from 'sonner';
import { useAuthStore } from '@/stores/authStore';
import i18n from '@/lib/i18n';
import { useErrorHandler } from '@/hooks/use-error-handler';
import { usePermissions } from '@/hooks/usePermissions';

interface CodexResetAutomationSettings {
  headroomMinutes: number;
  accounts: {
    key: string;
    enabled: boolean;
    channels: { id: string; name: string }[];
    lastOutcome: string | null;
    lastAttemptAt: string | null;
  }[];
}

type UpdateCodexResetAutomationSettingsInput = { headroomMinutes: number } | { accountKey: string; enabled: boolean };

const settingsQueryKey = ['channels', 'codexResetAutomationSettings'];

const CODEX_RESET_AUTOMATION_SETTINGS_QUERY = `
  query CodexResetAutomationSettings {
    codexResetAutomationSettings {
      headroomMinutes
      accounts {
        key
        enabled
        channels {
          id
          name
        }
        lastOutcome
        lastAttemptAt
      }
    }
  }
`;

const UPDATE_CODEX_RESET_AUTOMATION_SETTINGS_MUTATION = `
  mutation UpdateCodexResetAutomationSettings($input: UpdateCodexResetAutomationSettingsInput!) {
    updateCodexResetAutomationSettings(input: $input)
  }
`;

export function useCodexResetAutomationSettings(options?: { enabled?: boolean; refetchInterval?: number }) {
  const { hasSystemScope } = usePermissions();
  const userId = useAuthStore((state) => state.auth.user?.id ?? null);
  const canRead = hasSystemScope('read_settings') && hasSystemScope('read_channels');
  const query = useQuery({
    queryKey: [...settingsQueryKey, userId, canRead],
    enabled: canRead && options?.enabled !== false,
    refetchInterval: options?.refetchInterval,
    queryFn: async ({ signal }) => {
      const data = await graphqlRequest<{ codexResetAutomationSettings: CodexResetAutomationSettings }>(
        CODEX_RESET_AUTOMATION_SETTINGS_QUERY,
        undefined,
        undefined,
        { signal }
      );
      return data.codexResetAutomationSettings;
    },
  });
  return { data: query.data, isLoading: query.isLoading, isError: query.isError, canRead };
}

export function useUpdateCodexResetAutomationSettings() {
  const queryClient = useQueryClient();
  const { handleError } = useErrorHandler();

  return useMutation({
    mutationFn: (input: UpdateCodexResetAutomationSettingsInput) =>
      graphqlRequest<{ updateCodexResetAutomationSettings: boolean }>(UPDATE_CODEX_RESET_AUTOMATION_SETTINGS_MUTATION, { input }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: settingsQueryKey });
      toast.success(i18n.t('common.success.systemUpdated'));
    },
    onError: (error) => {
      handleError(error, i18n.t('common.errors.systemUpdateFailed'));
    },
  });
}
