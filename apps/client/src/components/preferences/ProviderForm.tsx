'use client';

import React, { useEffect, useState } from 'react';
import { motion } from 'framer-motion';
import { Check, Plus, X } from 'lucide-react';
import { SecretInput } from '@/components/ui/secret-input';
import { toastManager } from '@/components/ui/toast';
import { AI_PROVIDER_PRESETS } from '@/lib/constants';
import { GlobalModelProviderDTO } from '@/types/model-provider';
import { useModelProviderStore } from '@/lib/stores/model-provider-store';
import { useProviderFormStore } from '@/lib/stores/provider-form-store';
import * as m from '@/paraglide/messages';

interface ProviderFormProps {
  editingProviderKey: string | null;
  dynamicProviders: GlobalModelProviderDTO[];
  hasExistingProviders: boolean;
  userId?: string;
}

export function ProviderForm({
  editingProviderKey,
  dynamicProviders,
  hasExistingProviders,
  userId,
}: ProviderFormProps) {
  const formProviderKey = useProviderFormStore((s) => s.formProviderKey);
  const formName = useProviderFormStore((s) => s.formName);
  const formBaseUrl = useProviderFormStore((s) => s.formBaseUrl);
  const formApiKey = useProviderFormStore((s) => s.formApiKey);
  const formModels = useProviderFormStore((s) => s.formModels);
  const formSelectedModel = useProviderFormStore((s) => s.formSelectedModel);
  const formIsActive = useProviderFormStore((s) => s.formIsActive);
  const showApiKey = useProviderFormStore((s) => s.showApiKey);
  const isAddingFormModel = useProviderFormStore((s) => s.isAddingFormModel);
  const formNewModelName = useProviderFormStore((s) => s.formNewModelName);

  const patchDraft = useProviderFormStore((s) => s.patchDraft);
  const loadPreset = useProviderFormStore((s) => s.loadPreset);
  const addFormModel = useProviderFormStore((s) => s.addFormModel);
  const removeModelFromProvider = useModelProviderStore((s) => s.removeModelFromProvider);

  const [pendingDeleteModel, setPendingDeleteModel] = useState<string | null>(null);
  const [deletingModel, setDeletingModel] = useState<string | null>(null);

  useEffect(() => {
    if (!pendingDeleteModel) return;
    const timer = window.setTimeout(() => setPendingDeleteModel(null), 3000);
    return () => window.clearTimeout(timer);
  }, [pendingDeleteModel]);

  useEffect(() => {
    setPendingDeleteModel(null);
  }, [editingProviderKey]);

  const handleConfirmDeleteModel = async (model: string) => {
    if (deletingModel) return;
    const rem = formModels.filter((item) => item !== model);
    if (editingProviderKey) {
      if (formModels.length <= 1) return;
      setDeletingModel(model);
      try {
        await removeModelFromProvider(editingProviderKey, model, userId);
        patchDraft({
          formModels: rem,
          formSelectedModel: formSelectedModel === model ? rem[0] || '' : formSelectedModel,
        });
        setPendingDeleteModel(null);
        toastManager.add({
          title: m.provider_model_removed_title(),
          description: m.provider_model_removed_desc({ model }),
          type: 'success',
        });
      } catch (err) {
        toastManager.add({
          title: m.provider_model_remove_failed_title(),
          description: err instanceof Error ? err.message : m.common_retry_later(),
          type: 'error',
        });
      } finally {
        setDeletingModel(null);
      }
      return;
    }

    patchDraft({
      formModels: rem,
      formSelectedModel: formSelectedModel === model ? rem[0] || '' : formSelectedModel,
    });
    setPendingDeleteModel(null);
    toastManager.add({
      title: m.provider_model_removed_title(),
      description: m.provider_model_removed_desc({ model }),
      type: 'success',
    });
  };

  const allPresetKeys = [
    ...dynamicProviders.map((dp) => dp.providerKey),
    ...Object.keys(AI_PROVIDER_PRESETS),
  ];
  const uniquePresetKeys = Array.from(new Set(allPresetKeys));

  return (
    <motion.div
      initial={{ opacity: 0, y: 15 }}
      animate={{ opacity: 1, y: 0 }}
      exit={{ opacity: 0, y: 15 }}
      className="space-y-4"
    >
      {!editingProviderKey && (
        <div className="space-y-1.5">
          <label className="text-micro text-theme-muted font-medium">{m.provider_form_select_provider()}</label>
          <div className="flex flex-wrap gap-1.5">
            {uniquePresetKeys.map((k) => {
              const preset = AI_PROVIDER_PRESETS[k];
              const dynamic = dynamicProviders.find((p) => p.providerKey === k);
              const name = dynamic?.name || preset?.name || k;
              return (
                <button
                  key={k}
                  type="button"
                  onClick={() => loadPreset({ providerKey: k })}
                  className={`px-3 py-1.5 rounded-xl text-xs font-medium transition-all border flex items-center gap-1.5 cursor-pointer hover:scale-[1.02] active:scale-[0.98] ${
                    formProviderKey === k
                      ? 'bg-theme-foreground text-theme-bg border-theme-foreground font-semibold shadow-xs'
                      : 'bg-theme-surface border-theme-border text-theme-muted hover:text-theme-foreground'
                  }`}
                >
                  <span>{name}</span>
                  {formProviderKey === k && <Check className="w-3 h-3" />}
                </button>
              );
            })}
          </div>
        </div>
      )}

      {formProviderKey === 'custom' && (
        <div className="space-y-1">
          <label className="text-xs text-theme-muted font-medium">{m.provider_form_custom_name_label()}</label>
          <input
            type="text"
            value={formName}
            onChange={(e) => patchDraft({ formName: e.target.value })}
            placeholder={m.provider_form_custom_name_placeholder()}
            className="w-full px-3 py-2 bg-theme-surface border border-theme-border rounded-xl text-xs text-theme-foreground focus:outline-none focus:border-theme-primary transition-all"
          />
        </div>
      )}

      <div className="space-y-1">
        <label className="text-xs text-theme-muted font-medium">2. API Key</label>
        <SecretInput
          value={formApiKey}
          autoFocus
          visible={showApiKey}
          onVisibleChange={(next) => patchDraft({ showApiKey: next })}
          onChange={(e) => patchDraft({ formApiKey: e.target.value })}
          placeholder={
            formProviderKey === 'custom'
              ? m.provider_form_api_key_custom_placeholder()
              : m.provider_form_api_key_placeholder({ name: formName })
          }
          className="w-full pl-3.5 py-2.5 bg-theme-surface border border-theme-border rounded-xl text-xs text-theme-foreground font-mono focus:outline-none focus:border-theme-primary transition-all shadow-2xs placeholder:text-theme-muted/60"
        />
      </div>

      <div className="space-y-1">
        <label className="text-xs text-theme-muted font-medium">{m.provider_form_base_url_label()}</label>
        <input
          type="text"
          value={formBaseUrl}
          onChange={(e) => patchDraft({ formBaseUrl: e.target.value })}
          placeholder="https://api.your-domain.com/v1"
          className="w-full px-3 py-2 bg-theme-surface border border-theme-border rounded-xl text-xs text-theme-foreground font-mono focus:outline-none focus:border-theme-primary transition-all placeholder:text-theme-muted/50"
        />
      </div>

      <div className="space-y-1.5">
        <div className="flex items-center justify-between text-xs text-theme-muted font-medium">
          <span>{m.provider_form_default_model_label()}</span>
          {formModels.length > 0 && !isAddingFormModel && (
            <button
              type="button"
              onClick={() => patchDraft({ isAddingFormModel: true })}
              className="text-micro text-theme-muted hover:text-theme-foreground flex items-center gap-0.5 cursor-pointer"
            >
              <Plus className="w-3 h-3" />
              <span>{m.provider_form_add_more_models()}</span>
            </button>
          )}
        </div>

        {formModels.length > 0 ? (
          <div className="flex flex-wrap gap-1.5">
            {formModels.map((model) => {
              const isConfirming = pendingDeleteModel === model;
              const isDeleting = deletingModel === model;
              const canRemove = !editingProviderKey || formModels.length > 1;
              return (
                <div
                  key={model}
                  className={`group flex items-center gap-1.5 px-3 py-1.5 rounded-xl text-xs font-mono transition-all border cursor-pointer hover:scale-[1.02] active:scale-[0.98] ${
                    formSelectedModel === model
                      ? 'bg-theme-primary/10 text-theme-primary border-theme-primary font-semibold shadow-2xs'
                      : 'bg-theme-surface border-theme-border text-theme-muted hover:text-theme-foreground'
                  }`}
                  onClick={() => {
                    setPendingDeleteModel(null);
                    patchDraft({ formSelectedModel: model });
                  }}
                >
                  <span>{model}</span>
                  {formSelectedModel === model && (
                    <Check className="w-3 h-3 text-theme-primary" />
                  )}
                  {canRemove && (
                    <button
                      type="button"
                      disabled={isDeleting || Boolean(deletingModel)}
                      onClick={(e) => {
                        e.stopPropagation();
                        if (isConfirming) {
                          void handleConfirmDeleteModel(model);
                        } else {
                          setPendingDeleteModel(model);
                        }
                      }}
                      className={`ml-0.5 inline-flex items-center justify-center w-4 h-4 rounded-full transition-all duration-150 cursor-pointer disabled:opacity-50 ${
                        isConfirming
                          ? 'opacity-100 bg-rose-500 text-white shadow-2xs scale-105 hover:bg-rose-600'
                          : 'opacity-0 group-hover:opacity-100 text-theme-muted hover:text-rose-500 hover:bg-rose-500/10'
                      }`}
                      title={isConfirming ? m.provider_form_confirm_remove() : m.provider_form_remove_model()}
                      aria-label={isConfirming ? m.provider_form_confirm_remove() : m.provider_form_remove_model()}
                    >
                      {isConfirming ? (
                        <Check className="w-2.5 h-2.5 stroke-[2.5]" />
                      ) : (
                        <X className="w-3 h-3" />
                      )}
                    </button>
                  )}
                </div>
              );
            })}
          </div>
        ) : (
          <div className="flex items-center gap-2">
            <input
              type="text"
              value={formSelectedModel}
              onChange={(e) => {
                const value = e.target.value;
                patchDraft({
                  formSelectedModel: value,
                  formModels: value.trim() ? [value.trim()] : [],
                });
              }}
              placeholder={m.provider_form_model_id_placeholder()}
              className="w-full px-3 py-2 bg-theme-surface border border-theme-border rounded-xl text-xs text-theme-foreground font-mono focus:outline-none focus:border-theme-primary transition-all placeholder:text-theme-muted/50"
            />
          </div>
        )}

        {isAddingFormModel && formModels.length > 0 && (
          <div className="flex items-center gap-1.5 pt-1">
            <input
              type="text"
              value={formNewModelName}
              autoFocus
              onChange={(e) => patchDraft({ formNewModelName: e.target.value })}
              onKeyDown={(e) => {
                if (e.key === 'Enter') addFormModel();
              }}
              placeholder={m.provider_form_model_id_placeholder()}
              className="flex-1 px-2.5 py-1.5 bg-theme-surface border border-theme-border rounded-lg text-xs font-mono focus:outline-none focus:border-theme-primary"
            />
            <button
              type="button"
              onClick={addFormModel}
              className="px-3 py-1.5 bg-theme-foreground text-theme-bg rounded-lg text-micro font-semibold cursor-pointer"
            >
              {m.provider_form_add()}
            </button>
            <button
              type="button"
              onClick={() => patchDraft({ isAddingFormModel: false })}
              className="px-2.5 py-1.5 text-theme-muted hover:text-theme-foreground text-micro cursor-pointer"
            >
              {m.common_cancel()}
            </button>
          </div>
        )}
      </div>

      <label className="flex items-center gap-2 pt-1 text-xs text-theme-foreground cursor-pointer select-none">
        <input
          type="checkbox"
          checked={formIsActive || !hasExistingProviders}
          disabled={!hasExistingProviders}
          onChange={(e) => patchDraft({ formIsActive: e.target.checked })}
          className="rounded border-theme-border text-theme-primary focus:ring-theme-primary/30"
        />
        <span className="font-medium">{m.provider_form_set_default_provider()}</span>
      </label>
    </motion.div>
  );
}
