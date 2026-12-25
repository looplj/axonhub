// Purpose: Verify rendering contracts of the Claude Code compatibility settings row in disabled, enabled, empty-candidate, and failure states.
// Related files:
//   frontend/src/features/channels/components/model-chip.tsx
//   frontend/src/features/channels/components/commandcode-compatibility-settings.tsx
//   frontend/src/features/channels/data/schema.ts
//   frontend/src/locales/en/channels.json
//   frontend/src/locales/zh-CN/channels.json
// Applicable rules:
//   .agents/rules/frontend-general.md
import { useForm, type FieldValues, type UseFormReturn } from 'react-hook-form';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import i18n from '@/lib/i18n';
import { Form } from '@/components/ui/form';
import { CommandCodeCompatibilitySettings, resolveCompatibilityPopoverEmptyState } from './commandcode-compatibility-settings';
import { ModelChip } from './model-chip';

type CompatibilityForm = UseFormReturn<{ settings: { commandCodeCompatibility: { enabled?: boolean | null; models?: string[] | null } | null } }>;

function renderSettings(initial: { enabled?: boolean | null; models?: string[] | null }, supportedModels: string[], preview: { isUpdating?: boolean; isError?: boolean } = {}) {
  let formRef: CompatibilityForm | undefined;
  function Harness() {
    const form = useForm<FieldValues>({
      defaultValues: { settings: { commandCodeCompatibility: initial } },
    }) as unknown as CompatibilityForm;
    formRef = form;
    return (
      <Form {...form}>
        <CommandCodeCompatibilitySettings
          supportedModels={supportedModels}
          preview={{
            isUpdating: preview.isUpdating ?? false,
            isError: preview.isError ?? false,
            onRetry: () => undefined,
          }}
        />
      </Form>
    );
  }
  const html = renderToStaticMarkup(<Harness />);
  return { html, form: formRef! };
}

describe('CommandCodeCompatibilitySettings', () => {
  it('关闭且配置缺失时只显示标题、帮助与开关', async () => {
    await i18n.changeLanguage('en');
    const { html } = renderSettings({}, ['deepseek/deepseek-v4.1-flash']);
    expect(html).toContain('commandcode-anthropic-compatibility');
    expect(html).toContain('commandcode-anthropic-compatibility-enabled');
    expect(html).toContain('Claude Code<');
    expect(html).not.toContain('commandcode-anthropic-compatibility-models');
    expect(html).not.toContain('Upstream models');

    await i18n.changeLanguage('zh-CN');
    const zh = renderSettings({ enabled: null, models: null }, ['deepseek/deepseek-v4.1-flash']);
    expect(zh.html).toContain('Claude 兼容<');
    expect(zh.html).toContain('aria-label="Claude Code 兼容模式"');
    expect(zh.html).not.toContain('commandcode-anthropic-compatibility-models');
  });

  it('关闭时隐藏模型计数并保留已选模型和历史模型', async () => {
    for (const language of ['en', 'zh-CN']) {
      await i18n.changeLanguage(language);
      const models = ['a-model', 'b-model'];
      const { html, form } = renderSettings({ enabled: false, models }, ['a-model']);
      expect(html).not.toContain('role="status"');
      expect(html).not.toContain('commandcode-anthropic-compatibility-models');
      expect(form.getValues('settings.commandCodeCompatibility.models')).toEqual(models);
    }
  });

  it('开启未选择时展开模型区并提示暂不生效', async () => {
    await i18n.changeLanguage('en');
    const { html } = renderSettings({ enabled: true, models: [] }, ['deepseek/deepseek-v4.1-flash']);
    expect(html).toContain('commandcode-anthropic-compatibility-models');
    expect(html).not.toContain('commandcode-anthropic-compatibility-clear');
    expect(html).toContain('No models selected. Compatibility mode is inactive.');
  });

  it('开启已选时直接可见实际 ID 与移除入口（含历史值）', async () => {
    await i18n.changeLanguage('en');
    const { html } = renderSettings(
      { enabled: true, models: ['deepseek/deepseek-v4.1-flash', 'old-provider/model'] },
      ['deepseek/deepseek-v4.1-flash']
    );
    expect(html).toContain('deepseek/deepseek-v4.1-flash');
    expect(html).toContain('old-provider/model');
    expect(html).toContain('Remove model deepseek/deepseek-v4.1-flash');
    expect(html).toContain('Remove model old-provider/model');
    expect(html).toContain('commandcode-anthropic-compatibility-clear');
    expect(html).toContain('not in the current model list');
  });

  it('支持模型和兼容模型共用标签，手动标记只出现在手动添加的支持模型上', async () => {
    await i18n.changeLanguage('zh-CN');
    const model = 'deepseek/deepseek-v4.1-flash';
    const manual = renderToStaticMarkup(<ModelChip model={model} isManual onRemove={() => {}} />);
    const { html } = renderSettings({ enabled: true, models: [model] }, [model]);
    expect(manual).toContain('手动');
    expect(html).not.toContain('手动');
    for (const markup of [manual, html]) {
      expect(markup).toContain('data-slot="badge"');
      expect(markup).toContain(`aria-label="移除模型 ${model}"`);
    }
  });

  it('为长模型 ID 保留可区分的尾部与完整的移除按钮标签', async () => {
    await i18n.changeLanguage('en');
    const models = [
      'us.anthropic.claude-sonnet-4-5-20250929:standard',
      'us.anthropic.claude-sonnet-4-5-20250929:thinking',
    ];
    const { html } = renderSettings({ enabled: true, models }, models);
    for (const model of models) {
      expect(html).toContain(`>${model.slice(-14)}</span>`);
      expect(html).toContain(`aria-label="Remove model ${model}"`);
    }
  });

  it('当前列表为空但保留历史值时仍可管理', async () => {
    await i18n.changeLanguage('en');
    const { html } = renderSettings({ enabled: true, models: ['old-provider/model'] }, []);
    expect(html).toContain('No upstream models available. Add or fetch models first.');
    expect(html).toContain('old-provider/model');
    expect(html).toContain('Remove model old-provider/model');
  });

  it('超过直接展示上限时使用 +N 与双语正确的更多/历史提示', async () => {
    await i18n.changeLanguage('en');
    const singular = renderSettings(
      { enabled: true, models: ['a-model', 'b-model', 'c-model', 'old-provider/model'] },
      ['a-model', 'b-model', 'c-model']
    );
    expect(singular.html).toMatch(/<button[^>]+data-testid="commandcode-anthropic-compatibility-more"/);
    expect(singular.html).toContain('+1 more selected model');
    expect(singular.html).toContain('1 selected model is not in the current model list.');
    expect(singular.html).not.toContain('+1 more selected models');

    const plural = renderSettings(
      { enabled: true, models: ['a-model', 'b-model', 'c-model', 'old-1', 'old-2'] },
      ['a-model', 'b-model', 'c-model']
    );
    expect(plural.html).toContain('+2 more selected models');
    expect(plural.html).toContain('2 selected models are not in the current model list.');

    await i18n.changeLanguage('zh-CN');
    const zh = renderSettings(
      { enabled: true, models: ['a-model', 'b-model', 'c-model', 'old-provider/model'] },
      ['a-model', 'b-model', 'c-model']
    );
    expect(zh.html).toContain('还有 1 个已选模型');
    expect(zh.html).toContain('已选择的 1 个模型不在当前模型列表中。');
    expect(zh.html).not.toContain('+1 more selected model');
  });

  it('浮层空状态区分搜索无结果、预览失败与当前无候选', () => {
    expect(
      resolveCompatibilityPopoverEmptyState({ hasSearchQuery: true, hasCandidates: false, isError: true })
    ).toBe('noMatches');
    expect(
      resolveCompatibilityPopoverEmptyState({ hasSearchQuery: false, hasCandidates: false, isError: true })
    ).toBe('updateFailed');
    expect(
      resolveCompatibilityPopoverEmptyState({ hasSearchQuery: false, hasCandidates: false, isError: false })
    ).toBe('empty');
    expect(
      resolveCompatibilityPopoverEmptyState({ hasSearchQuery: true, hasCandidates: true, isError: false })
    ).toBe('noMatches');
  });

  it('预览更新与失败状态区分，选择不丢失', async () => {
    await i18n.changeLanguage('en');
    const updating = renderSettings({ enabled: true, models: ['a-model'] }, ['a-model'], { isUpdating: true });
    expect(updating.html).toContain('Updating model preview…');
    expect(updating.html).toContain('a-model');

    const failed = renderSettings({ enabled: true, models: ['a-model'] }, ['a-model'], { isError: true });
    expect(failed.html).toContain('Could not update the model preview. Your selection is retained.');
    expect(failed.html).toContain('commandcode-anthropic-compatibility-retry-preview');
    expect(failed.html).toContain('a-model');
    expect(failed.html).not.toContain('No upstream models available');

    const failedEmpty = renderSettings({ enabled: true, models: [] }, [], { isError: true });
    expect(failedEmpty.html).toContain('Could not update the model preview. Your selection is retained.');
    expect(failedEmpty.html).not.toContain('No upstream models available');
  });
});
