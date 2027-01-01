import type { AuditEvent, CurrentPrincipal } from '@iris-gate/sdk-web';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { navEntries } from '@/components/dashboard/nav-items';
import { writeDashboardSession } from '@/lib/session';
import { apiDown, dashboardSession, ME, problem, stubApi, USER_ID } from '@/test-support/fakes';
import { startRequest } from '@/test-support/next-request';
import { renderToHtml } from '@/test-support/render';
import messages from '../../../../../messages/en.json';
import type { SearchParams } from './audit-filters';
import AuditLogPage from './page';

vi.mock('next/cache', () => ({ refresh: vi.fn() }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const ME_ROUTE = 'GET /v1/me';
const EVENTS_ROUTE = 'GET /v1/audit-events';
const LOGS_READ = 'logs.read';
const FAKE_CURSOR = 'fake-cursor';

const WRITTEN_ACTIONS = [
  'api_key.created',
  'api_key.rolled',
  'api_key.revoked',
  'member.invited',
  'member.joined',
  'member.role_changed',
  'member.removed',
  'invitation.revoked',
  'merchant.created',
  'merchant.approved',
  'merchant.suspended',
  'merchant.reactivated',
  'merchant.ownership_transferred',
];

const EVENT: AuditEvent = {
  id: '44444444-4444-4444-8444-444444444444',
  action: 'member.role_changed',
  entity_type: 'membership',
  entity_id: '55555555-5555-4555-8555-555555555555',
  actor_type: 'user',
  actor_id: USER_ID,
  data: { previous_role: 'viewer', role: 'developer' },
  occurred_at: '2026-12-30T12:00:00Z',
};

function caller(permissions: string[], status = 'active'): CurrentPrincipal {
  return { ...ME, permissions, merchant: { ...ME.merchant, status } } as CurrentPrincipal;
}

function stubEvents(
  events: AuditEvent[] = [EVENT],
  nextCursor: string | null = null,
  me = caller([LOGS_READ]),
) {
  return stubApi({
    [ME_ROUTE]: () => Response.json(me),
    [EVENTS_ROUTE]: () => Response.json({ data: events, next_cursor: nextCursor }),
  });
}

const openLog = async (searchParams: SearchParams = {}) =>
  renderToHtml(await AuditLogPage({ searchParams: Promise.resolve(searchParams) }));

function eventQueries(calls: ReturnType<typeof stubApi>) {
  return calls.filter(({ route }) => route === EVENTS_ROUTE).map(({ query }) => query);
}

/** Table only: the filter repeats the action labels. */
function table(html: string): string {
  return /<table.*<\/table>/s.exec(html)?.[0] ?? '';
}

beforeEach(async () => {
  startRequest({ 'x-iris-path': '/en/dashboard/audit-log' });
  await writeDashboardSession(dashboardSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('AUL1 filter and cursor', () => {
  it('reach the API, without a limit', async () => {
    const calls = stubEvents();

    await openLog({ action: 'api_key.created', cursor: FAKE_CURSOR });

    expect(eventQueries(calls)).toEqual([{ action: 'api_key.created', cursor: FAKE_CURSOR }]);
  });

  it.each<[string, SearchParams]>([
    ['nothing', {}],
    ['an unknown action', { action: 'payment.exploded' }],
    ['a repeated action', { action: ['api_key.created', 'api_key.rolled'] }],
    ['the empty field of the form', { action: '', cursor: '' }],
    ['a repeated cursor', { cursor: [FAKE_CURSOR, FAKE_CURSOR] }],
    ['a cursor longer than the API accepts', { cursor: 'c'.repeat(513) }],
    ['a cursor with whitespace', { cursor: `${FAKE_CURSOR} next` }],
    ['a cursor with a control character', { cursor: `${FAKE_CURSOR}\u0000` }],
    ['a limit', { limit: '0' }],
  ])('are left out when the URL has %s', async (_case, searchParams) => {
    const calls = stubEvents();

    await openLog(searchParams);

    expect(eventQueries(calls)).toEqual([{}]);
  });

  it('offers every action the API writes and keeps the current one selected', async () => {
    stubEvents();

    const html = await openLog({ action: 'member.removed' });

    const options = [...html.matchAll(/<option value="([^"]*)"/g)].map(([, value]) => value);
    expect(options).toEqual(['', ...WRITTEN_ACTIONS]);
    expect(html).toMatch(/<option value="member\.removed" selected=""/);
  });

  it('drops the cursor when the filter changes', async () => {
    stubEvents();

    const html = await openLog({ action: 'member.removed', cursor: FAKE_CURSOR });

    // A GET form replaces the whole query with its own fields.
    const form = /<form.*<\/form>/s.exec(html)?.[0] ?? '';
    const fields = [...form.matchAll(/\sname="([^"]*)"/g)].map(([, name]) => name);
    expect(fields).toEqual(['action']);
    expect(form).not.toMatch(/<form[^>]*(method|action)=/);
  });

  it('keeps the filter in the link to the next page', async () => {
    stubEvents([EVENT], 'cursor/2');

    const html = await openLog({ action: 'member.role_changed' });

    expect(html).toContain('<nav ');
    expect(html).toContain(`aria-label="${messages.audit_log.pagination}"`);
    expect(html).toContain(
      'href="/en/dashboard/audit-log?action=member.role_changed&amp;cursor=cursor%2F2"',
    );
    expect(html).not.toContain(messages.audit_log.first_page);
  });

  it('links back to the first page of the same filter', async () => {
    stubEvents();

    const html = await openLog({ action: 'member.role_changed', cursor: FAKE_CURSOR });

    expect(html).toContain('<nav ');
    expect(html).toContain('href="/en/dashboard/audit-log?action=member.role_changed"');
    expect(html).not.toContain(messages.audit_log.next_page);
  });

  it('omits pagination navigation when there is no link', async () => {
    stubEvents();

    const html = await openLog();

    expect(html).not.toContain('<nav');
  });

  it('shows a notice and first-page link when the API rejects a cursor', async () => {
    stubApi({
      [ME_ROUTE]: () => Response.json(caller([LOGS_READ])),
      [EVENTS_ROUTE]: () => problem(400, 'validation_error'),
    });

    const html = await openLog({ action: 'member.role_changed', cursor: FAKE_CURSOR });

    expect(html).toContain(messages.audit_log.invalid_cursor);
    expect(html).toContain(messages.audit_log.first_page);
    expect(html).toContain('href="/en/dashboard/audit-log?action=member.role_changed"');
    expect(html).not.toContain('<table');
    expect(html).not.toContain('<nav');
  });
});

describe('AUL2 events table', () => {
  it('shows the translated action, the actor, the target and the details', async () => {
    stubEvents();

    const rows = table(await openLog());

    expect(rows).toContain(messages.audit_log.actions.member.role_changed);
    expect(rows).toContain(messages.audit_log.actor.user);
    expect(rows).toContain(EVENT.actor_id);
    expect(rows).toContain(EVENT.entity_id);
    expect(rows).toContain('previous_role: viewer');
    expect(rows).toContain('dateTime="2026-12-30T12:00:00Z"');
  });

  it.each(['payout.sent', 'api_key', 'member', 'constructor'])(
    'shows the raw name of the unknown action %s',
    async (action) => {
      stubEvents([{ ...EVENT, action }]);

      expect(table(await openLog())).toContain(`>${action}<`);
    },
  );

  it('shows data as text, never as HTML', async () => {
    stubEvents([{ ...EVENT, data: { reason: '<img src=x onerror=alert(1)>' } }]);

    const rows = table(await openLog());

    expect(rows).toContain('reason: &lt;img src=x onerror=alert(1)&gt;');
    expect(rows).not.toContain('<img');
  });

  it('shows nested values as JSON', async () => {
    stubEvents([{ ...EVENT, data: { scopes: ['payments.read'], grace: null } }]);

    const rows = table(await openLog());

    expect(rows).toContain('scopes: [&quot;payments.read&quot;]');
    expect(rows).toContain('grace: null');
  });

  it.each<[string, AuditEvent['data']]>([
    ['undefined', undefined],
    ['empty', {}],
  ])(
    'omits the target id and details list when entity_id is null and data is %s',
    async (_kind, data) => {
      stubEvents([{ ...EVENT, entity_id: null, data }]);

      const rows = table(await openLog());

      expect(rows).toContain(EVENT.entity_type);
      expect(rows).not.toContain('<ul');
      expect(rows).not.toMatch(/<div[^>]*><\/div>/);
    },
  );

  it('labels the table and marks column headers with scope="col"', async () => {
    stubEvents();

    const rows = table(await openLog());

    expect(rows).toContain(`aria-label="${messages.audit_log.title}"`);
    expect(rows.match(/<th\b[^>]*\bscope="col"/g)).toHaveLength(5);
  });

  it('says so when nothing matches', async () => {
    stubEvents([]);

    const html = await openLog({ action: 'member.removed' });

    expect(html).toContain(messages.audit_log.empty);
    expect(html).not.toContain('<table');
  });
});

describe('AUL3 access', () => {
  it('renders NoAccess without logs.read', async () => {
    stubApi({
      [ME_ROUTE]: () => Response.json(caller(['payments.read'])),
      [EVENTS_ROUTE]: () => problem(403, 'insufficient_scope'),
    });

    const html = await openLog();

    expect(html).toContain(messages.dashboard.no_access.title);
    expect(html).not.toContain(messages.audit_log.title);
  });

  it('is open to a pending merchant', async () => {
    stubEvents([EVENT], null, caller([LOGS_READ], 'pending'));

    expect(table(await openLog())).toContain(EVENT.actor_id);
  });

  it('leaves an API failure to error.tsx', async () => {
    stubApi({ [ME_ROUTE]: () => Response.json(caller([LOGS_READ])), [EVENTS_ROUTE]: apiDown });

    await expect(openLog()).rejects.toThrow('fetch failed');
  });

  it('still throws a 400 validation_error when no cursor was sent', async () => {
    stubApi({
      [ME_ROUTE]: () => Response.json(caller([LOGS_READ])),
      [EVENTS_ROUTE]: () => problem(400, 'validation_error'),
    });

    await expect(openLog()).rejects.toMatchObject({ status: 400, code: 'validation_error' });
  });

  it('offers the sidebar entry only with logs.read', () => {
    expect(navEntries.find(({ href }) => href === '/dashboard/audit-log')).toMatchObject({
      labelKey: 'audit_log.title',
      permission: LOGS_READ,
    });
  });
});
