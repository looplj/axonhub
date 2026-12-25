// 职责: 为全量阶梯（usage_volume）选择落档依据：本计费项词元数，或整个输入长度。
// 关联文件:
//   frontend/src/components/model-price-editor.tsx
//   frontend/src/components/price-schedule-editor.tsx
//   frontend/src/locales/en.json
//   frontend/src/locales/zh.json
//   frontend/src/locales/en/base.json
//   frontend/src/locales/zh-CN/base.json
// 遵循的 Rules:
//   .agents/rules/frontend-i18n.md
// 注意事项:
//   空值表示按本计费项词元数落档，旧价格没有该字段时必须保持这一行为。
import type { Control, FieldPath, FieldValues } from 'react-hook-form';
import { useTranslation } from 'react-i18next';
import { FormControl, FormField, FormItem, FormLabel } from '@/components/ui/form';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';

export function PriceTierBasisSelect<TValues extends FieldValues>({
  control,
  name,
}: {
  control: Control<TValues>;
  name: FieldPath<TValues>;
}) {
  const { t } = useTranslation();

  return (
    <FormField
      control={control}
      name={name}
      render={({ field }) => (
        <FormItem className='flex flex-wrap items-center gap-2'>
          <FormLabel className='text-muted-foreground text-xs font-normal'>{t('price.tierBasis')}</FormLabel>
          <Select onValueChange={field.onChange} value={field.value || 'item_tokens'}>
            <FormControl>
              <SelectTrigger size='sm' className='h-7 min-w-0 flex-1 text-xs' data-testid='price-tier-basis'>
                <SelectValue />
              </SelectTrigger>
            </FormControl>
            <SelectContent>
              <SelectItem value='item_tokens'>{t('price.tierBasis_item_tokens')}</SelectItem>
              <SelectItem value='input_length'>{t('price.tierBasis_input_length')}</SelectItem>
            </SelectContent>
          </Select>
        </FormItem>
      )}
    />
  );
}
