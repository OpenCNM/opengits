'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import { Check, Copy } from 'lucide-react';
import { cn } from '@/lib/utils';

export function useCopyToClipboard(resetMs = 2000) {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current) clearTimeout(timerRef.current);
    };
  }, []);

  const copy = useCallback(
    async (text: string): Promise<boolean> => {
      if (!text) return false;
      try {
        await navigator.clipboard.writeText(text);
        setCopied(true);
        if (timerRef.current) clearTimeout(timerRef.current);
        timerRef.current = setTimeout(() => setCopied(false), resetMs);
        return true;
      } catch (err) {
        console.warn('[useCopyToClipboard] clipboard write failed:', err);
        return false;
      }
    },
    [resetMs]
  );

  return { copied, copy };
}

export interface CopyButtonProps {
  text: string;
  label?: string;
  copiedLabel?: string;
  title?: string;
  className?: string;
  iconClassName?: string;
  resetMs?: number;
  onCopied?: () => void;
}

export function CopyButton({
  text,
  label,
  copiedLabel,
  title,
  className,
  iconClassName = 'w-3.5 h-3.5',
  resetMs = 2000,
  onCopied,
}: CopyButtonProps) {
  const { copied, copy } = useCopyToClipboard(resetMs);

  const handleClick = async () => {
    const ok = await copy(text);
    if (ok) onCopied?.();
  };

  return (
    <button
      type="button"
      onClick={handleClick}
      title={title ?? (copied ? copiedLabel : label)}
      className={cn(
        'inline-flex items-center gap-1.5 transition-colors cursor-pointer',
        className
      )}
    >
      {copied ? (
        <Check className={cn(iconClassName, 'text-emerald-500')} />
      ) : (
        <Copy className={iconClassName} />
      )}
      {(copied ? copiedLabel : label) && (
        <span>{copied ? copiedLabel : label}</span>
      )}
    </button>
  );
}
