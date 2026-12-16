'use client';

import React, { useState, useCallback, useEffect, useRef } from 'react';
import { Share, Check } from 'lucide-react';
import * as m from '@/paraglide/messages';
import { cn } from '@/lib/utils';
import { toastManager } from '@/components/ui/toast';
import {
  Tooltip,
  TooltipPopup,
  TooltipProvider,
  TooltipTrigger,
} from '@/components/ui/tooltip';

export interface ChapterShareButtonProps {
  title?: string | null;
  className?: string;
  isPublic?: boolean;
  variant?: 'default' | 'inline';
}

export function detectActiveHeadingAnchor(root?: Document | HTMLElement): string | null {
  if (typeof window === 'undefined') return null;

  if (window.location.hash) {
    const clean = window.location.hash.replace(/^#/, '');
    if (clean) return clean;
  }

  const scrollY = window.scrollY || document.documentElement.scrollTop;
  if (scrollY < 140) {
    return null;
  }

  const docRoot = root || document.getElementById('doc-content-area') || document.querySelector('article') || document.querySelector('main');
  if (!docRoot) return null;

  const headings = Array.from(docRoot.querySelectorAll('h1[id], h2[id], h3[id], h4[id]')) as HTMLElement[];
  if (headings.length === 0) return null;

  const readingLine = 160;
  let activeHeading: HTMLElement | null = null;

  for (const h of headings) {
    const rect = h.getBoundingClientRect();
    if (rect.top <= readingLine) {
      activeHeading = h;
    } else {
      break;
    }
  }

  return activeHeading?.id || null;
}

export function ChapterShareButton({
  title,
  className = '',
  isPublic = true,
  variant = 'default',
}: ChapterShareButtonProps) {
  const [copied, setCopied] = useState(false);
  const resetTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (resetTimerRef.current) clearTimeout(resetTimerRef.current);
    };
  }, []);

  const handleShare = useCallback(async () => {
    if (typeof window === 'undefined') return;

    let targetUrl = window.location.href;
    const activeAnchor = detectActiveHeadingAnchor();

    if (activeAnchor && !window.location.hash) {
      try {
        const urlObj = new URL(targetUrl);
        urlObj.hash = activeAnchor;
        targetUrl = urlObj.toString();
        window.history.replaceState(window.history.state, '', targetUrl);
      } catch {
      }
    }

    const isMobile = /iPhone|iPad|iPod|Android/i.test(navigator.userAgent || '');
    if (isMobile && typeof navigator !== 'undefined' && typeof navigator.share === 'function') {
      try {
        await navigator.share({
          title: title || document.title,
          url: targetUrl,
        });
        return;
      } catch (err: unknown) {
        if (err instanceof Error && err.name === 'AbortError') return;
      }
    }

    try {
      if (navigator?.clipboard?.writeText) {
        await navigator.clipboard.writeText(targetUrl);
      } else {
        const textarea = document.createElement('textarea');
        textarea.value = targetUrl;
        textarea.style.position = 'fixed';
        textarea.style.opacity = '0';
        document.body.appendChild(textarea);
        textarea.select();
        document.execCommand('copy');
        document.body.removeChild(textarea);
      }

      setCopied(true);

      toastManager.add({
        type: 'success',
        title: m.doc_share_copied_title(),
        description: m.doc_share_copied_desc(),
      });

      if (resetTimerRef.current) clearTimeout(resetTimerRef.current);
      resetTimerRef.current = setTimeout(() => {
        setCopied(false);
      }, 2000);
    } catch {
      toastManager.add({
        type: 'error',
        title: m.toast_action_failed(),
      });
    }
  }, [title]);

  if (!isPublic) {
    return null;
  }

  const isInline = variant === 'inline';
  const label = copied ? m.common_copied() : m.doc_share_button();
  const tooltipText = copied ? m.doc_share_copied_title() : m.doc_share_tooltip();

  return (
    <TooltipProvider delay={300}>
      <Tooltip>
        <TooltipTrigger
          type="button"
          onClick={handleShare}
          aria-label={tooltipText}
          className={cn(
            'group inline-flex items-center justify-center font-sans text-xs font-medium tracking-[0.01em] leading-none whitespace-nowrap shrink-0 select-none cursor-pointer',
            'transition-[background-color,color,box-shadow,border-color,transform] duration-200 ease-out active:scale-[0.97]',
            'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-theme-primary/50 focus-visible:ring-offset-2 focus-visible:ring-offset-theme-bg',
            isInline
              ? cn(
                  'h-7 px-2.5 gap-1.5 rounded-full ring-1 ring-inset',
                  copied
                    ? 'bg-theme-primary/10 text-theme-foreground ring-theme-primary/35'
                    : 'bg-theme-foreground/[0.04] text-theme-muted ring-theme-border/80 hover:bg-theme-foreground/[0.08] hover:text-theme-foreground hover:ring-theme-foreground/20'
                )
              : cn(
                  'h-8 px-2.5 gap-1.5 rounded-lg border',
                  copied
                    ? 'bg-theme-primary/10 text-theme-foreground border-theme-primary/35'
                    : 'bg-theme-surface/60 text-theme-muted border-theme-border/60 hover:bg-theme-surface hover:text-theme-foreground hover:border-theme-border'
                ),
            className
          )}
        >
          <span
            className="relative inline-flex size-3.5 shrink-0 items-center justify-center"
            aria-hidden="true"
          >
            <Share
              className={cn(
                'size-3.5 stroke-[1.85] transition-all duration-200 ease-out',
                copied
                  ? 'scale-50 opacity-0'
                  : 'scale-100 opacity-100 group-hover:-translate-y-[0.5px]'
              )}
            />
            <Check
              className={cn(
                'absolute size-3.5 stroke-[2.25] text-theme-primary transition-all duration-200 ease-out',
                copied ? 'scale-100 opacity-100' : 'scale-50 opacity-0'
              )}
            />
          </span>
          <span className="[text-box:trim-both_cap_alphabetic]">{label}</span>
        </TooltipTrigger>
        <TooltipPopup
          side="top"
          sideOffset={6}
          className="bg-theme-surface text-theme-foreground border-theme-border font-sans text-xs px-2.5 py-1 rounded-lg shadow-sm"
        >
          {tooltipText}
        </TooltipPopup>
      </Tooltip>
    </TooltipProvider>
  );
}
