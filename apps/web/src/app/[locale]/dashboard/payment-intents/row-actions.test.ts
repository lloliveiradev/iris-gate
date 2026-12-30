import { createElement, type ReactNode } from 'react';
import type { PaymentIntent } from '@iris-gate/sdk-web';
import { describe, expect, it, vi } from 'vitest';
import { QueryProvider } from '@/components/providers/query-provider';
import { renderToHtml } from '@/test-support/render';
import messages from '../../../../../messages/en.json';
import { PaymentIntentRowActions } from './row-actions';

vi.mock('next/cache', () => ({ refresh: vi.fn(), revalidatePath: vi.fn() }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));
// A closed Radix menu renders none of its items on the server, so this one is always open.
vi.mock('@/components/ui/dropdown-menu', () => {
  const Open = ({ children }: { children?: ReactNode }) => children;
  return {
    DropdownMenu: Open,
    DropdownMenuContent: Open,
    DropdownMenuItem: Open,
    DropdownMenuLabel: Open,
    DropdownMenuSeparator: Open,
    DropdownMenuTrigger: Open,
  };
});

const { authorize, capture } = messages.dashboard.payment_intents.actions;

function intentWith(status: PaymentIntent['status']): PaymentIntent {
  return {
    id: 'fake-intent',
    status,
    amount: { amount_cents: 12990, currency: 'BRL' },
    created_at: '2026-12-30T12:00:00Z',
  } as PaymentIntent;
}

function menu(
  { mayAuthorize, mayCapture }: { mayAuthorize: boolean; mayCapture: boolean },
  status: PaymentIntent['status'] = 'authorized',
): Promise<string> {
  const actions = createElement(PaymentIntentRowActions, {
    intent: intentWith(status),
    mayAuthorize,
    mayCapture,
  });
  return renderToHtml(createElement(QueryProvider, null, actions));
}

describe('payment row menu', () => {
  it('offers authorize only with payments.write', async () => {
    await expect(menu({ mayAuthorize: true, mayCapture: false }, 'pending')).resolves.toContain(
      authorize,
    );

    const html = await menu({ mayAuthorize: false, mayCapture: false }, 'pending');
    expect(html).not.toContain(authorize);
    expect(html).not.toContain(capture);
  });

  it('offers capture only with payments.capture', async () => {
    await expect(menu({ mayAuthorize: true, mayCapture: true })).resolves.toContain(capture);

    const html = await menu({ mayAuthorize: true, mayCapture: false });
    expect(html).toContain(authorize);
    expect(html).not.toContain(capture);
  });
});
