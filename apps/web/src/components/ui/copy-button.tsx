'use client';

import { useEffect, useRef, useState } from 'react';
import { Check, Copy } from 'lucide-react';
import { Button } from '@/components/ui/button';

const COPIED_FEEDBACK_MS = 1500;

interface CopyButtonProps {
  value: string;
  /** Translated text of the button. */
  label: string;
  /** Translated text that replaces `label` for a moment after the copy. */
  copiedLabel: string;
  /** Accessible name when the visible `label` does not tell sibling buttons apart. */
  ariaLabel?: string;
}

export function CopyButton({ value, label, copiedLabel, ariaLabel }: CopyButtonProps) {
  const [copied, setCopied] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);

  useEffect(() => () => clearTimeout(timer.current), []);

  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
    } catch {
      // The browser refuses outside a secure context. The label then stays as it is, and the value
      // next to the button can still be selected.
      return;
    }
    setCopied(true);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setCopied(false), COPIED_FEEDBACK_MS);
  }

  return (
    <>
      <Button type="button" variant="outline" size="sm" aria-label={ariaLabel} onClick={copy}>
        {copied ? <Check className="text-emerald-500" aria-hidden /> : <Copy aria-hidden />}
        <span>{copied ? copiedLabel : label}</span>
      </Button>
      <span className="sr-only" aria-live="polite">
        {copied ? copiedLabel : ''}
      </span>
    </>
  );
}
