'use client';

import React from 'react';
import { useRouter } from 'next/navigation';
import { signIn } from 'next-auth/react';
import { Compass, ArrowRight, ShieldCheck, Sparkles } from 'lucide-react';
import { AnimatedModal } from '@/components/ui/AnimatedModal';
import { toastManager } from '@/components/ui/toast';
import { usePermissionStore } from '@/lib/permissions/permission-store';
import { useGuestStore } from '@/lib/stores/guest-store';
import * as m from '@/paraglide/messages';
import { GitHubIcon } from '@/components/icons/BrandIcons';

export function SignInOptionsModal() {
  const router = useRouter();
  const isOpen = usePermissionStore((s) => s.signInOptionsOpen);
  const args = usePermissionStore((s) => s.signInOptionsArgs);
  const closeModal = usePermissionStore((s) => s.closeSignInOptions);

  const handleGitHubLogin = () => {
    const callbackUrl = args?.targetRepo
      ? `/docs/${args.targetRepo.owner}/${args.targetRepo.repo}`
      : args?.callbackUrl || (typeof window !== 'undefined' ? window.location.href : '/');
    closeModal();
    void signIn('github', { callbackUrl });
  };

  const handleGuestContinue = () => {
    const repoIdentifier = args?.targetRepo
      ? `${args.targetRepo.owner}/${args.targetRepo.repo}`
      : null;
    useGuestStore.getState().setGuestMode(true, repoIdentifier);
    toastManager.add({
      type: 'info',
      title: m.auth_guest_welcome_toast(),
    });
    closeModal();

    if (args?.targetRepo) {
      router.push(`/docs/${args.targetRepo.owner}/${args.targetRepo.repo}`);
    } else if (args?.callbackUrl && args.callbackUrl !== '/auth/signin') {
      router.push(args.callbackUrl);
    } else {
      router.push('/');
    }
  };

  return (
    <AnimatedModal
      isOpen={isOpen}
      onClose={closeModal}
      size="md"
      className="p-0 overflow-hidden"
    >
      <div className="relative p-6 sm:p-8 flex flex-col font-sans">
        <div className="absolute top-0 left-1/2 -translate-x-1/2 w-64 h-24 bg-theme-primary/10 rounded-full blur-3xl pointer-events-none" />

        <div className="relative z-10 flex flex-col items-center text-center mb-6">
          <div className="inline-flex items-center gap-1.5 px-3 py-1 rounded-full border border-theme-border/80 bg-theme-surface/70 text-theme-muted text-micro font-medium mb-3">
            <Sparkles className="w-3 h-3 text-theme-primary" />
            <span>OpenGits</span>
          </div>

          <h2 className="text-lg sm:text-xl font-bold tracking-tight text-theme-foreground mb-1.5">
            {m.auth_modal_title()}
          </h2>
          <p className="text-xs text-theme-muted max-w-sm">
            {m.auth_modal_subtitle()}
          </p>
        </div>

        {args?.targetRepo && (
          <div className="relative z-10 mb-5 p-3 rounded-xl border border-theme-border/60 bg-theme-surface/40 flex items-center justify-between gap-3 text-xs">
            <div className="flex items-center gap-2 min-w-0">
              <span className="text-theme-muted">{m.common_read()}:</span>
              <span className="font-mono font-medium text-theme-foreground truncate">
                {args.targetRepo.owner}/{args.targetRepo.repo}
              </span>
            </div>
            {args.targetRepo.title && (
              <span className="text-micro text-theme-muted truncate max-w-[140px]">
                {args.targetRepo.title}
              </span>
            )}
          </div>
        )}

        <div className="relative z-10 flex flex-col gap-3">
          <button
            type="button"
            onClick={handleGitHubLogin}
            className="group relative w-full p-4 rounded-2xl border-2 border-theme-primary/30 hover:border-theme-primary bg-theme-surface/60 hover:bg-theme-surface transition-all text-left flex items-start gap-4 cursor-pointer shadow-sm active:scale-[0.99]"
          >
            <div className="w-10 h-10 rounded-xl bg-theme-primary text-theme-primary-fg flex items-center justify-center shrink-0 shadow-sm transition-transform group-hover:scale-105">
              <GitHubIcon className="w-5 h-5" />
            </div>

            <div className="flex-1 min-w-0">
              <div className="flex items-center gap-2 mb-1">
                <span className="text-sm font-semibold text-theme-foreground group-hover:text-theme-primary transition-colors">
                  {m.auth_modal_github_title()}
                </span>
                <span className="px-1.5 py-0.5 rounded text-micro font-medium bg-theme-primary/10 text-theme-primary border border-theme-primary/20">
                  {m.auth_modal_github_badge()}
                </span>
              </div>
              <p className="text-xs text-theme-muted leading-relaxed">
                {m.auth_modal_github_desc()}
              </p>
            </div>

            <div className="shrink-0 self-center text-theme-muted group-hover:text-theme-primary group-hover:translate-x-0.5 transition-all">
              <ArrowRight className="w-4 h-4" />
            </div>
          </button>

          <button
            type="button"
            onClick={handleGuestContinue}
            className="group relative w-full p-4 rounded-2xl border border-theme-border/80 hover:border-theme-border bg-theme-surface/40 hover:bg-theme-surface/80 transition-all text-left flex items-start gap-4 cursor-pointer active:scale-[0.99]"
          >
            <div className="w-10 h-10 rounded-xl bg-theme-surface border border-theme-border/80 text-theme-foreground flex items-center justify-center shrink-0 transition-transform group-hover:scale-105">
              <Compass className="w-5 h-5 text-theme-primary" />
            </div>

            <div className="flex-1 min-w-0">
              <div className="flex items-center gap-2 mb-1">
                <span className="text-sm font-semibold text-theme-foreground">
                  {m.auth_modal_guest_title()}
                </span>
                <span className="px-1.5 py-0.5 rounded text-micro font-medium bg-theme-surface text-theme-muted border border-theme-border/60">
                  {m.auth_modal_guest_badge()}
                </span>
              </div>
              <p className="text-xs text-theme-muted leading-relaxed">
                {m.auth_modal_guest_desc()}
              </p>
            </div>

            <div className="shrink-0 self-center text-theme-muted group-hover:text-theme-foreground group-hover:translate-x-0.5 transition-all">
              <ArrowRight className="w-4 h-4" />
            </div>
          </button>
        </div>

        <div className="relative z-10 mt-6 pt-4 border-t border-theme-border/40 flex items-center justify-center gap-2 text-micro text-theme-muted">
          <ShieldCheck className="w-3.5 h-3.5 text-theme-muted" />
          <span>{m.auth_modal_footer_note()}</span>
        </div>
      </div>
    </AnimatedModal>
  );
}
