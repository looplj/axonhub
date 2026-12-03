import { useEffect, useState } from 'react';
import { useErrorHandler } from '@/hooks/use-error-handler';
import { useChannels } from '../context/channels-context';
import { useChannelDetails } from '../data/channels';
import { type Channel } from '../data/schema';
import { ChannelsActionDialog } from './channels-action-dialog';
import { ChannelsAPIKeyManagementDialog } from './channels-api-key-management-dialog';
import { ChannelsArchiveDialog } from './channels-archive-dialog';
import { ChannelsAvailabilityDialog } from './channels-availability-dialog';
import { ChannelsBulkApplyTemplateDialog } from './channels-bulk-apply-template-dialog';
import { ChannelsBulkArchiveDialog } from './channels-bulk-archive-dialog';
import { ChannelsBulkAutoDisableDialog } from './channels-bulk-auto-disable-dialog';
import { ChannelsBulkClearTemplateDialog } from './channels-bulk-clear-template-dialog';
import { ChannelsBulkManageTagsDialog } from './channels-bulk-manage-tags-dialog';
import { ChannelsBulkDeleteDialog } from './channels-bulk-delete-dialog';
import { ChannelsBulkDisableDialog } from './channels-bulk-disable-dialog';
import { ChannelsBulkEnableDialog } from './channels-bulk-enable-dialog';
import { ChannelsBulkImportDialog } from './channels-bulk-import-dialog';
import { ChannelsBulkOrderingDialog } from './channels-bulk-ordering-dialog';
import { ChannelsBulkTestDialog } from './channels-bulk-test-dialog';
import { ChannelsDeleteDialog } from './channels-delete-dialog';
import { ChannelsDisabledAPIKeysDialog } from './channels-disabled-api-keys-dialog';
import { ChannelsEndpointsDialog } from './channels-endpoints-dialog';
import { ChannelsErrorResolvedDialog } from './channels-error-resolved-dialog';
import { ChannelsModelMappingDialog } from './channels-model-mapping-dialog';
import { ChannelsModelPriceDialog } from './channels-model-price-dialog';
import { ChannelsOverrideDialog } from './channels-override-dialog';
import { ChannelsProxyDialog } from './channels-proxy-dialog';
import { ChannelsRateLimitDialog } from './channels-rate-limit-dialog';
import { ChannelsStatusDialog } from './channels-status-dialog';
import { ChannelsSystemSettingsDialog } from './channels-system-settings-dialog';
import { ChannelsTemplateManagerDialog } from './channels-template-manager-dialog';
import { ChannelsTestDialog } from './channels-test-dialog';
import { ChannelsTestHistoryDrawer } from './channels-test-history-drawer';
import { ChannelsTransformOptionsDialog } from './channels-transform-options-dialog';

const GLOBAL_CHANNEL_DIALOGS = new Set([
  'add',
  'templates',
  'channelSettings',
  'bulkArchive',
  'bulkDisable',
  'bulkEnable',
  'bulkTest',
  'bulkDelete',
  'bulkManageTags',
  'bulkApplyTemplate',
  'bulkAutoDisable',
  'bulkClearTemplate',
  'bulkImport',
  'bulkOrdering',
]);

const PARTIAL_ROW_SAFE_DIALOGS = new Set(['delete', 'archive', 'status', 'errorResolved', 'testHistory']);

export function ChannelsDialogs() {
  const { open, setOpen, currentRow: partialCurrentRow, setCurrentRow, selectedChannels } = useChannels();
  const { handleError } = useErrorHandler();

  const isRowDialog = Boolean(open && !GLOBAL_CHANNEL_DIALOGS.has(open));
  const allowPartialFallback = Boolean(open && PARTIAL_ROW_SAFE_DIALOGS.has(open));
  const target = isRowDialog && partialCurrentRow ? `${open}/${partialCurrentRow.id}` : null;

  const [session, setSession] = useState<{
    target: string | null;
    id: number;
    resolvedRow: Channel | null;
  }>(() => ({
    target,
    id: target ? 1 : 0,
    resolvedRow: null,
  }));

  const baseSession =
    session.target === target
      ? session
      : {
          target,
          id: target ? session.id + 1 : session.id,
          resolvedRow: target ? null : session.resolvedRow,
        };

  const detailsQuery = useChannelDetails(partialCurrentRow?.id, {
    enabled: Boolean(target),
    dialogSession: baseSession.id,
  });

  const loadedRow =
    target && partialCurrentRow
      ? detailsQuery.data?.id === partialCurrentRow.id
        ? detailsQuery.data
        : detailsQuery.isError && allowPartialFallback
          ? partialCurrentRow
          : null
      : null;

  const nextResolvedRow = !partialCurrentRow
    ? null
    : (loadedRow ?? (baseSession.resolvedRow?.id === partialCurrentRow.id ? baseSession.resolvedRow : null));

  if (
    session.target !== baseSession.target ||
    session.id !== baseSession.id ||
    session.resolvedRow !== nextResolvedRow
  ) {
    setSession({
      target: baseSession.target,
      id: baseSession.id,
      resolvedRow: nextResolvedRow,
    });
  }

  useEffect(() => {
    if (loadedRow && partialCurrentRow?.id === loadedRow.id && partialCurrentRow !== loadedRow) {
      setCurrentRow(loadedRow);
    }
  }, [loadedRow, partialCurrentRow, setCurrentRow]);

  useEffect(() => {
    if (!target || !detailsQuery.isError || allowPartialFallback) return;
    handleError(detailsQuery.error);
    setOpen(null);
    setCurrentRow(null);
  }, [allowPartialFallback, detailsQuery.error, detailsQuery.isError, handleError, setCurrentRow, setOpen, target]);

  useEffect(() => {
    if (isRowDialog || !partialCurrentRow) return;
    // Cancel delayed cleanup if a row dialog reopens during its close animation.
    const timeout = setTimeout(() => setCurrentRow(null), 500);
    return () => clearTimeout(timeout);
  }, [isRowDialog, partialCurrentRow, setCurrentRow]);

  // List rows intentionally contain only fields required by visible columns.
  // Delay row-scoped dialogs until the current dialog session's snapshot has
  // resolved so stale cache entries or hidden columns never leak into forms.
  const currentRow = target ? loadedRow : nextResolvedRow;
  const rowDialogKey = currentRow ? `${currentRow.id}-${baseSession.id}` : '';
  return (
    <>
      <ChannelsSystemSettingsDialog />

      <ChannelsTemplateManagerDialog open={open === 'templates'} onOpenChange={(isOpen) => setOpen(isOpen ? 'templates' : null)} />

      <ChannelsActionDialog key='channel-add' open={open === 'add'} onOpenChange={(isOpen) => setOpen(isOpen ? 'add' : null)} />

      <ChannelsBulkArchiveDialog />

      <ChannelsBulkDisableDialog />

      <ChannelsBulkEnableDialog />

      <ChannelsBulkTestDialog />

      <ChannelsBulkDeleteDialog />

      <ChannelsBulkManageTagsDialog />

      <ChannelsBulkApplyTemplateDialog
        open={open === 'bulkApplyTemplate'}
        onOpenChange={(isOpen) => setOpen(isOpen ? 'bulkApplyTemplate' : null)}
        selectedChannels={selectedChannels}
      />

      <ChannelsBulkAutoDisableDialog
        open={open === 'bulkAutoDisable'}
        onOpenChange={(isOpen) => setOpen(isOpen ? 'bulkAutoDisable' : null)}
        selectedChannels={selectedChannels}
      />

      <ChannelsBulkClearTemplateDialog />

      <ChannelsBulkImportDialog isOpen={open === 'bulkImport'} onClose={() => setOpen(null)} />

      <ChannelsBulkOrderingDialog open={open === 'bulkOrdering'} onOpenChange={(isOpen) => setOpen(isOpen ? 'bulkOrdering' : null)} />

      {currentRow && (
        <>
          <ChannelsActionDialog
            key={`channel-edit-${rowDialogKey}`}
            onOpenModelMapping={() => setOpen('modelMapping')}
            open={open === 'edit'}
            onOpenChange={(isOpen) => {
              if (isOpen) {
                setOpen('edit');
              } else {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsActionDialog
            key={`channel-duplicate-${rowDialogKey}`}
            open={open === 'duplicate'}
            onOpenChange={(isOpen) => {
              if (isOpen) {
                setOpen('duplicate');
              } else {
                setOpen(null);
              }
            }}
            duplicateFromRow={currentRow}
          />

          <ChannelsActionDialog
            key={`channel-view-models-${rowDialogKey}`}
            onOpenModelMapping={() => setOpen('modelMapping')}
            open={open === 'viewModels'}
            onOpenChange={(isOpen) => {
              if (isOpen) {
                setOpen('viewModels');
              } else {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
            showModelsPanel={true}
          />

          <ChannelsDeleteDialog
            key={`channel-delete-${rowDialogKey}`}
            open={open === 'delete'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          {/* <ChannelsSettingsDialog
            key={`channel-settings-${rowDialogKey}`}
            open={open === 'settings'}
            onOpenChange={() => {
              setOpen('settings')
            }}
            currentRow={currentRow}
          /> */}

          <ChannelsModelMappingDialog
            key={`channel-model-mapping-${rowDialogKey}`}
            open={open === 'modelMapping'}
            onOpenChange={(isOpen) => {
              if (isOpen) {
                setOpen('modelMapping');
              } else {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsModelPriceDialog key={`channel-price-${rowDialogKey}`} />

          <ChannelsOverrideDialog
            key={`channel-overrides-${rowDialogKey}`}
            open={open === 'overrides'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsProxyDialog
            key={`channel-proxy-${rowDialogKey}`}
            open={open === 'proxy'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsStatusDialog
            key={`channel-status-${rowDialogKey}`}
            open={open === 'status'}
            onOpenChange={(isOpen) => {
              if (isOpen) {
                setOpen('status');
              } else {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsArchiveDialog
            key={`channel-archive-${rowDialogKey}`}
            open={open === 'archive'}
            onOpenChange={(isOpen) => {
              if (isOpen) {
                setOpen('archive');
              } else {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsTestDialog
            key={`channel-test-${rowDialogKey}`}
            open={open === 'test'}
            onOpenChange={(isOpen: boolean) => {
              if (isOpen) {
                setOpen('test');
              } else {
                setOpen(null);
              }
            }}
            channel={currentRow}
          />

          <ChannelsTestHistoryDrawer
            key={`channel-test-history-${rowDialogKey}`}
            open={open === 'testHistory'}
            onOpenChange={(isOpen) => {
              if (isOpen) {
                setOpen('testHistory');
              } else {
                setOpen(null);
              }
            }}
            channel={currentRow}
          />

          <ChannelsErrorResolvedDialog
            key={`channel-error-resolved-${rowDialogKey}`}
            open={open === 'errorResolved'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
          />

          <ChannelsTransformOptionsDialog
            key={`channel-transform-options-${rowDialogKey}`}
            open={open === 'transformOptions'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsRateLimitDialog
            key={`channel-rate-limit-${rowDialogKey}`}
            open={open === 'rateLimit'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsEndpointsDialog
            key={`channel-endpoints-${rowDialogKey}`}
            open={open === 'endpoints'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
            channel={currentRow}
          />

          <ChannelsDisabledAPIKeysDialog
            key={`channel-disabled-api-keys-${rowDialogKey}`}
            open={open === 'disabledAPIKeys'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsAvailabilityDialog
            key={`channel-availability-${rowDialogKey}`}
            open={open === 'availability'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />

          <ChannelsAPIKeyManagementDialog
            key={`channel-key-management-${rowDialogKey}`}
            open={open === 'keyManagement'}
            onOpenChange={(isOpen) => {
              if (!isOpen) {
                setOpen(null);
              }
            }}
            currentRow={currentRow}
          />
        </>
      )}
    </>
  );
}
