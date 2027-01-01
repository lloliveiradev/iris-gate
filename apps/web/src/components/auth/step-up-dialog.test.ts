import { createElement, type ReactNode } from 'react';
import { describe, expect, it, vi } from 'vitest';
import { renderToHtml } from '@/test-support/render';
import messages from '../../../messages/en.json';
import { StepUpDialog } from './step-up-dialog';
import { useStepUp } from './use-step-up';

vi.mock('@/app/[locale]/dashboard/reauthenticate-action', () => ({
  reauthenticateAction: vi.fn(),
}));
// Radix renders a dialog in a portal, which does not exist on the server.
vi.mock('@/components/ui/dialog', () => {
  const Inline = ({ children }: { children?: ReactNode }) => children;
  return {
    Dialog: ({ open, children }: { open: boolean; children?: ReactNode }) =>
      open ? children : null,
    DialogContent: Inline,
    DialogDescription: Inline,
    DialogFooter: Inline,
    DialogHeader: Inline,
    DialogTitle: Inline,
  };
});

const copy = messages.step_up;
const ignore = () => {};

function dialogHtml(open: boolean): Promise<string> {
  return renderToHtml(
    createElement(StepUpDialog, { open, onConfirmed: ignore, onCancelled: ignore }),
  );
}

describe('StepUpDialog', () => {
  it('asks for the current password and offers a way out', async () => {
    const html = await dialogHtml(true);

    expect(html).toContain(copy.title);
    expect(html).toContain(copy.description);
    expect(html).toContain(copy.cancel);
    expect(html).toContain(copy.submit);
    expect(html).toMatch(/<input[^>]*type="password"/);
    expect(html).toMatch(/<input[^>]*autoComplete="current-password"/i);
    expect(html).toMatch(/<input[^>]*maxLength="128"/i);
  });

  it('renders nothing while closed', async () => {
    await expect(dialogHtml(false)).resolves.toBe('');
  });
});

describe('useStepUp', () => {
  it('starts with the dialog closed', async () => {
    const Host = () => useStepUp().dialog;

    await expect(renderToHtml(createElement(Host))).resolves.toBe('');
  });
});
