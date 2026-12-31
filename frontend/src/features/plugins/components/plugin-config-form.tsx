'use client';

import { useEffect, useState } from 'react';
import { IconPlus, IconX } from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { PLUGIN_SECRET_MASK, usePluginConfigLabels, useUpdatePluginSettings, type Plugin, type PluginConfigField } from '../data/plugins';

type FieldValue = string | boolean | string[];

interface PluginConfigFormProps {
  plugin: Plugin;
}

export function PluginConfigForm({ plugin }: PluginConfigFormProps) {
  const { t } = useTranslation();
  const updateSettings = useUpdatePluginSettings();
  const { data: configLabels } = usePluginConfigLabels(plugin.id, plugin.configFields.some((field) => Boolean(field.labelsFromKV)));
  const labelsByField = new Map<string, Map<string, string>>();
  for (const { field, reference, label } of configLabels ?? []) {
    let labels = labelsByField.get(field);
    if (!labels) {
      labels = new Map();
      labelsByField.set(field, labels);
    }
    labels.set(reference, label);
  }
  const [priority, setPriority] = useState(String(plugin.priority));
  const [values, setValues] = useState<Record<string, FieldValue>>({});
  const [secrets, setSecrets] = useState<Record<string, { edited: boolean; value: string }>>({});
  const snapshot = JSON.stringify({
    id: plugin.id,
    priority: plugin.priority,
    config: plugin.config,
    fields: plugin.configFields,
  });

  useEffect(() => {
    const saved = JSON.parse(snapshot) as {
      priority: number;
      config: Plugin['config'];
      fields: Plugin['configFields'];
    };
    const nextValues: Record<string, FieldValue> = {};
    const nextSecrets: Record<string, { edited: boolean; value: string }> = {};
    for (const field of saved.fields) {
      if (field.format === 'secret' && field.type !== 'array') {
        nextSecrets[field.name] = { edited: false, value: '' };
        continue;
      }
      nextValues[field.name] = initialFieldValue(field, saved.config);
    }
    setValues(nextValues);
    setSecrets(nextSecrets);
    setPriority(String(saved.priority));
  }, [snapshot]);

  const save = () => {
    const parsedPriority = Number.parseInt(priority, 10);
    if (Number.isNaN(parsedPriority)) {
      return;
    }
    const config: Record<string, unknown> = {};
    for (const field of plugin.configFields) {
      if (field.format === 'secret' && field.type !== 'array') {
        const secret = secrets[field.name];
        config[field.name] = secret?.edited && secret.value !== '' ? secret.value : PLUGIN_SECRET_MASK;
        continue;
      }
      const raw = values[field.name];
      if (field.type === 'boolean') {
        config[field.name] = raw === true || raw === 'true';
        continue;
      }
      if (field.type === 'array') {
        // Blank rows are dropped; an empty list is saved as [] so clearing a defaulted list sticks.
        const items = Array.isArray(raw) ? raw : [];
        config[field.name] = items
          .map((item) => (field.format === 'secret' ? item : item.trim()))
          .filter((item) => item.trim() !== '');
        continue;
      }
      // An empty input means unset; an empty string would fail enum checks and does not satisfy required.
      if (raw === undefined || raw === '') {
        continue;
      }
      if (field.type === 'integer') {
        const parsed = Number.parseInt(String(raw), 10);
        if (!Number.isNaN(parsed)) {
          config[field.name] = parsed;
        }
        continue;
      }
      if (field.type === 'number') {
        const parsed = Number(raw);
        if (!Number.isNaN(parsed)) {
          config[field.name] = parsed;
        }
        continue;
      }
      config[field.name] = String(raw);
    }
    updateSettings.mutate({ id: plugin.id, priority: parsedPriority, config });
  };

  return (
    <div className='space-y-4'>
      <div className='space-y-2'>
        <Label htmlFor={`plugin-priority-${plugin.id}`}>{t('plugins.config.priority')}</Label>
        <Input
          id={`plugin-priority-${plugin.id}`}
          type='number'
          value={priority}
          onChange={(event) => setPriority(event.target.value)}
        />
      </div>
      {plugin.configFields.length === 0 && <p className='text-muted-foreground text-sm'>{t('plugins.config.empty')}</p>}
      {plugin.configFields.map((field) => (
        <ConfigInput
          key={field.name}
          pluginID={plugin.id}
          field={field}
          value={values[field.name]}
          secretValue={secrets[field.name]?.value ?? ''}
          secretStored={plugin.config[field.name] === PLUGIN_SECRET_MASK}
          rowLabels={labelsByField.get(field.name)}
          onValueChange={(value) => setValues((current) => ({ ...current, [field.name]: value }))}
          onSecretChange={(value) =>
            setSecrets((current) => ({ ...current, [field.name]: { edited: true, value } }))
          }
        />
      ))}
      <div className='flex justify-end'>
        <Button type='button' onClick={save} disabled={updateSettings.isPending}>
          {updateSettings.isPending ? t('plugins.config.saving') : t('plugins.config.save')}
        </Button>
      </div>
    </div>
  );
}

function ConfigInput({
  pluginID,
  field,
  value,
  secretValue,
  secretStored,
  rowLabels,
  onValueChange,
  onSecretChange,
}: {
  pluginID: string;
  field: PluginConfigField;
  value: FieldValue | undefined;
  secretValue: string;
  secretStored: boolean;
  rowLabels?: ReadonlyMap<string, string>;
  onValueChange: (value: FieldValue) => void;
  onSecretChange: (value: string) => void;
}) {
  const { t } = useTranslation();
  const inputID = `plugin-${pluginID}-${field.name}`;
  const label = field.title || field.name;

  return (
    <div className='space-y-2'>
      <Label htmlFor={inputID}>
        {label}
        {field.required && (
          <span className='text-destructive' aria-label={t('plugins.config.required')} title={t('plugins.config.required')}>
            *
          </span>
        )}
      </Label>
      {field.description && <p className='text-muted-foreground text-sm'>{field.description}</p>}
      {field.type === 'array' ? (
        <StringListInput
          id={inputID}
          items={Array.isArray(value) ? value : []}
          onChange={onValueChange}
          secret={field.format === 'secret'}
          labels={rowLabels}
        />
      ) : field.format === 'secret' ? (
        <Input
          id={inputID}
          type='password'
          autoComplete='new-password'
          value={secretValue}
          placeholder={secretStored ? t('plugins.config.secretPlaceholder') : undefined}
          required={field.required}
          onChange={(event) => onSecretChange(event.target.value)}
        />
      ) : field.enumValues.length > 0 ? (
        <Select value={value !== undefined && value !== '' ? String(value) : undefined} onValueChange={onValueChange}>
          <SelectTrigger id={inputID}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {field.enumValues.map((item) => (
              <SelectItem key={item} value={item}>
                {item}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      ) : field.type === 'boolean' ? (
        <Switch id={inputID} checked={value === true} onCheckedChange={onValueChange} />
      ) : (
        <Input
          id={inputID}
          type={field.type === 'integer' || field.type === 'number' ? 'number' : 'text'}
          step={field.type === 'integer' ? 1 : undefined}
          min={field.minimum ?? undefined}
          max={field.maximum ?? undefined}
          value={typeof value === 'string' ? value : ''}
          required={field.required}
          onChange={(event) => onValueChange(event.target.value)}
        />
      )}
    </div>
  );
}

function StringListInput({
  id,
  items,
  onChange,
  secret,
  labels,
}: {
  id: string;
  items: string[];
  onChange: (items: string[]) => void;
  secret: boolean;
  labels?: ReadonlyMap<string, string>;
}) {
  const { t } = useTranslation();
  // Keep ordinary list inputs available when empty. Secret entries are added explicitly.
  const rows = secret || items.length > 0 ? items : [''];

  return (
    <div className='space-y-2'>
      {rows.map((item, index) => {
        const masked = secret && item.startsWith(`${PLUGIN_SECRET_MASK}:`);
        const label = masked ? labels?.get(item) : undefined;
        return (
          <div key={index} className='flex items-end gap-2'>
            {secret && <span className='text-muted-foreground flex h-9 shrink-0 items-center text-xs tabular-nums'>#{index + 1}</span>}
            <div className='min-w-0 flex-1 space-y-1'>
              {label && <span className='block truncate text-sm' title={label}>{label}</span>}
              <Input
                id={index === 0 ? id : undefined}
                type={secret ? 'password' : 'text'}
                autoComplete={secret ? 'new-password' : undefined}
                value={masked ? '' : item}
                placeholder={masked ? t('plugins.config.secretPlaceholder') : t('plugins.config.itemPlaceholder', { index: index + 1 })}
                onChange={(event) => onChange(rows.map((current, i) => (i === index ? event.target.value : current)))}
                onKeyDown={(event) => {
                  if (event.key === 'Enter' && !event.nativeEvent.isComposing) {
                    event.preventDefault();
                    onChange([...rows.slice(0, index + 1), '', ...rows.slice(index + 1)]);
                  }
                }}
              />
            </div>
            <Button
              type='button'
              variant='ghost'
              size='icon'
              className='text-muted-foreground hover:text-destructive size-9 shrink-0'
              aria-label={t('plugins.config.removeItem')}
              title={t('plugins.config.removeItem')}
              disabled={!secret && rows.length === 1 && item === ''}
              onClick={() => onChange(rows.filter((_, i) => i !== index))}
            >
              <IconX className='size-4' />
            </Button>
          </div>
        );
      })}
      <Button id={rows.length === 0 ? id : undefined} type='button' variant='outline' size='sm' onClick={() => onChange([...rows, ''])}>
        <IconPlus className='size-4' />
        {t('plugins.config.addItem')}
      </Button>
    </div>
  );
}

function parseDefault(field: PluginConfigField): unknown {
  if (!field.defaultJSON) {
    return undefined;
  }
  try {
    return JSON.parse(field.defaultJSON);
  } catch {
    return undefined;
  }
}

function initialFieldValue(field: PluginConfigField, config: Record<string, unknown>): FieldValue {
  const current = config[field.name];
  if (field.type === 'array') {
    const source = Array.isArray(current) ? current : parseDefault(field);
    return Array.isArray(source) ? source.map(String) : [];
  }
  if (field.type === 'boolean') {
    if (typeof current === 'boolean') {
      return current;
    }
    if (field.defaultJSON) {
      try {
        return JSON.parse(field.defaultJSON) === true;
      } catch {
        return false;
      }
    }
    return false;
  }
  if (current !== undefined && current !== null) {
    return String(current);
  }
  if (field.defaultJSON) {
    try {
      const parsed = JSON.parse(field.defaultJSON);
      return parsed === null || parsed === undefined ? '' : String(parsed);
    } catch {
      return '';
    }
  }
  return '';
}
