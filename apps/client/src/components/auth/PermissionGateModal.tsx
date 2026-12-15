'use client';

import React from 'react';
import { signIn } from 'next-auth/react';
import { BookmarkPlus, Sparkles } from 'lucide-react';
import { AnimatedModal } from '@/components/ui/AnimatedModal';
import { usePermissionStore } from '@/lib/permissions/permission-store';
import * as m from '@/paraglide/messages';
import { GitHubIcon } from '@/components/icons/BrandIcons';

export function PermissionGateModal() {
  const isOpen = usePermissionStore((s) => s.permissionGateOpen);
  const gateOptions = usePermissionStore((s) => s.gateOptions);
  const closeGate = usePermissionStore((s) => s.closePermissionGate);

  if (!gateOptions) return null;

  const isAiLevel = gateOptions.level === 'AI_COMPUTE';
  const defaultTitle = isAiLevel ? m.gate_ai_compute_title() : m.gate_user_asset_title();
  const defaultDesc = isAiLevel ? m.gate_ai_compute_desc() : m.gate_user_asset_desc();
  const title = gateOptions.title || defaultTitle;
  const contextDesc = gateOptions.contextText || defaultDesc;

  const handleGitHubSignIn = () => {
    closeGate();
    const callbackUrl = typeof window !== 'undefined' ? window.location.href : '/';
    void signIn('github', { callbackUrl });
  };

  return (
    <AnimatedModal
      isOpen={isOpen}
      onClose={closeGate}
      size="sm"
      className="p-0 overflow-hidden"
    >
      <div className="relative p-6 sm:p-7 flex flex-col items-center text-center font-sans">
        <div className="absolute top-0 left-1/2 -translate-x-1/2 w-48 h-24 bg-theme-primary/10 rounded-full blur-2xl pointer-events-none" />

        <div className="relative z-10 w-12 h-12 rounded-2xl bg-theme-surface border border-theme-border/80 flex items-center justify-center text-theme-primary mb-4 shadow-sm">
          {isAiLevel ? (
            <Sparkles className="w-6 h-6 animate-pulse" />
          ) : (
            <BookmarkPlus className="w-6 h-6" />
          )}
        </div>

        <h3 className="relative z-10 text-base sm:text-lg font-semibold tracking-tight text-theme-foreground mb-2">
          {title}
        </h3>

        <p className="relative z-10 text-xs text-theme-muted leading-relaxed max-w-sm mb-6">
          {contextDesc}
        </p>

        <div className="relative z-10 w-full flex flex-col gap-2.5">
          <button
            type="button"
            onClick={handleGitHubSignIn}
            className="group w-full flex items-center justify-center gap-2.5 px-4 py-2.5 rounded-xl bg-theme-primary text-theme-primary-fg text-xs font-medium hover:opacity-90 active:scale-[0.98] transition-all cursor-pointer shadow-sm"
          >
            <GitHubIcon className="w-4 h-4 transition-transform group-hover:rotate-6" />
            <span>{isAiLevel ? m.gate_login_and_bind_btn() : m.gate_login_github_btn()}</span>
          </button>

          <button
            type="button"
            onClick={closeGate}
            className="w-full py-2 rounded-xl text-xs text-theme-muted hover:text-theme-foreground hover:bg-theme-surface/60 transition-colors cursor-pointer"
          >
            {m.gate_dismiss_btn()}
          </button>
        </div>
      </div>
    </AnimatedModal>
  );
}
