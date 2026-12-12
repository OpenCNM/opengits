'use client';

import React, { useState } from 'react';
import { Eye, EyeOff } from 'lucide-react';
import { cn } from '@/lib/utils';

export interface SecretInputProps extends Omit<React.InputHTMLAttributes<HTMLInputElement>, 'type'> {
  visible?: boolean;
  onVisibleChange?: (visible: boolean) => void;
  wrapperClassName?: string;
}

export function SecretInput({
  visible: controlledVisible,
  onVisibleChange,
  className,
  wrapperClassName,
  ...rest
}: SecretInputProps) {
  const [uncontrolledVisible, setUncontrolledVisible] = useState(false);
  const isControlled = controlledVisible !== undefined;
  const visible = isControlled ? controlledVisible : uncontrolledVisible;

  const toggle = () => {
    const next = !visible;
    if (!isControlled) setUncontrolledVisible(next);
    onVisibleChange?.(next);
  };

  return (
    <div className={cn('relative', wrapperClassName)}>
      {/* Use type="text" + WebkitTextSecurity so browser password managers do not hijack API key fields. */}
      <input
        {...rest}
        type="text"
        style={{ WebkitTextSecurity: visible ? 'none' : 'disc', ...rest.style } as React.CSSProperties}
        className={cn('pr-10', className)}
      />
      <button
        type="button"
        onClick={toggle}
        className="absolute right-3 top-1/2 -translate-y-1/2 text-theme-muted hover:text-theme-foreground transition-colors cursor-pointer"
      >
        {visible ? <EyeOff className="w-4 h-4" /> : <Eye className="w-4 h-4" />}
      </button>
    </div>
  );
}
