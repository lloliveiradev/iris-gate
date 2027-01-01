import { createElement, type ReactNode } from 'react';
import type { CurrentPrincipal, Invitation, Member } from '@iris-gate/sdk-web';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { writeDashboardSession } from '@/lib/session';
import { dashboardSession, ME, MERCHANT_ID, problem, stubApi, USER_ID } from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import { renderToHtml } from '@/test-support/render';
import messages from '../../../../../messages/en.json';
import DashboardLayout from '../layout';
import { InviteForm } from './invite-dialog';
import TeamPage from './page';
import { RemoveMemberDialog } from './remove-member-dialog';

vi.mock('next/cache', () => ({ refresh: vi.fn() }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));
// A Radix dialog renders into a portal, which has no output on the server.
vi.mock('@/components/ui/dialog', () => {
  const Open = ({ children }: { children?: ReactNode }) => children;
  return {
    Dialog: Open,
    DialogContent: Open,
    DialogDescription: Open,
    DialogFooter: Open,
    DialogHeader: Open,
    DialogTitle: Open,
  };
});

const ME_ROUTE = 'GET /v1/me';
const MEMBERS_ROUTE = 'GET /v1/members';
const INVITATIONS_ROUTE = 'GET /v1/invitations';
const TEAM_HREF = 'href="/en/dashboard/team"';
const CREATED_AT = '2026-12-30T12:00:00Z';

const { team } = messages;
const NO_ACCESS = messages.dashboard.no_access.title;

const MANAGER: CurrentPrincipal = { ...ME, permissions: ['members.manage'] };

const ANA: Member = {
  user_id: USER_ID,
  name: 'Ana Admin',
  email: 'ana@example.com',
  role: 'admin',
  status: 'active',
  created_at: CREATED_AT,
};
const OLGA: Member = { ...ANA, user_id: 'fake-owner', name: 'Olga Owner', role: 'owner' };
const VITOR: Member = { ...ANA, user_id: 'fake-viewer', name: 'Vitor Viewer', role: 'viewer' };
const RITA: Member = { ...VITOR, user_id: 'fake-removed', name: 'Rita Gone', status: 'removed' };

function invitation(status: Invitation['status']): Invitation {
  return {
    id: `fake-${status}`,
    email: `${status}@example.com`,
    role: 'viewer',
    status,
    expires_at: CREATED_AT,
    created_at: CREATED_AT,
  };
}

function stubTeam({
  me = MANAGER,
  members = [OLGA, ANA, VITOR, RITA],
  invitations = [],
}: { me?: CurrentPrincipal; members?: Member[]; invitations?: Invitation[] } = {}) {
  return stubApi({
    [ME_ROUTE]: () => Response.json(me),
    [MEMBERS_ROUTE]: () => Response.json({ data: members }),
    [INVITATIONS_ROUTE]: () => Response.json({ data: invitations }),
  });
}

async function renderPage(): Promise<string> {
  return renderToHtml(await TeamPage());
}

/** The table row that contains `text`. */
function rowOf(html: string, text: string): string {
  const row = html.split('<tr').find((part) => part.includes(text));
  if (!row) throw new Error(`no row with ${text}`);
  return row;
}

beforeEach(async () => {
  startRequest({ 'x-iris-path': '/en/dashboard/team' });
  await writeDashboardSession(dashboardSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('team navigation', () => {
  it('shows the entry only with members.manage', async () => {
    stubTeam();
    const manager = await renderToHtml(await DashboardLayout({ children: null }));
    expect(manager).toContain(TEAM_HREF);

    stubTeam({ me: { ...ME, permissions: ['payments.read'] } });
    const other = await renderToHtml(await DashboardLayout({ children: null }));
    expect(other).not.toContain(TEAM_HREF);
  });
});

describe('TEAM2 caller without members.manage', () => {
  it.each([
    ['both lists', [MEMBERS_ROUTE, INVITATIONS_ROUTE]],
    ['the members', [MEMBERS_ROUTE]],
    ['the invitations', [INVITATIONS_ROUTE]],
  ])('sees NoAccess when the API refuses %s', async (_lists, refused) => {
    const answer = (route: string) => () =>
      refused.includes(route) ? problem(403, 'insufficient_scope') : Response.json({ data: [] });
    stubApi({
      [ME_ROUTE]: () => Response.json({ ...ME, permissions: [] }),
      [MEMBERS_ROUTE]: answer(MEMBERS_ROUTE),
      [INVITATIONS_ROUTE]: answer(INVITATIONS_ROUTE),
    });

    const html = await renderPage();

    expect(html).toContain(NO_ACCESS);
    expect(html).not.toContain(team.invite.open);
  });

  it('leaves any other failure to error.tsx', async () => {
    stubApi({
      [ME_ROUTE]: () => Response.json(MANAGER),
      [MEMBERS_ROUTE]: () => problem(500, 'internal'),
      [INVITATIONS_ROUTE]: () => Response.json({ data: [] }),
    });

    await expect(TeamPage()).rejects.toMatchObject({ status: 500 });
  });
});

describe('members', () => {
  it('hides removed members', async () => {
    stubTeam();

    const html = await renderPage();

    expect(html).toContain(VITOR.name);
    expect(html).not.toContain(RITA.name);
  });

  it('offers removal on every row except the one of the owner', async () => {
    stubTeam();

    const html = await renderPage();

    expect(rowOf(html, OLGA.name)).not.toContain('<button');
    expect(rowOf(html, ANA.name)).toContain(`>${team.members.remove}</button>`);
    expect(rowOf(html, VITOR.name)).toContain(`>${team.members.remove}</button>`);
  });

  it('marks the row of the signed-in user', async () => {
    stubTeam();

    const html = await renderPage();

    expect(rowOf(html, ANA.name)).toContain(team.members.you);
    expect(rowOf(html, VITOR.name)).not.toContain(team.members.you);
  });

  it.each([
    ['only for the signed-in user', ANA, true],
    ['not for anyone else', VITOR, false],
  ])('warns about losing access %s', async (_case, member, isSelf) => {
    const html = await renderToHtml(
      createElement(RemoveMemberDialog, {
        merchantId: MERCHANT_ID,
        member,
        isSelf,
        onClose: () => {},
      }),
    );

    expect(html.includes(team.remove.self_body)).toBe(isSelf);
    expect(html).toContain(`${team.remove.submit}</button>`);
  });

  it('sends a user who removed themself to login', async () => {
    stubApi({ [ME_ROUTE]: () => problem(401, 'invalid_token') });

    await expect(redirectOf(() => TeamPage())).resolves.toContain('/en/login?reason=session_ended');
  });
});

describe('invitations', () => {
  it('shows the status of the API and offers to revoke only a pending one', async () => {
    const statuses = ['pending', 'accepted', 'expired', 'revoked'] as const;
    stubTeam({ invitations: statuses.map(invitation) });

    const html = await renderPage();

    for (const status of statuses) {
      const row = rowOf(html, `${status}@example.com`);
      expect(row).toContain(team.invitations.status[status]);
      expect(row.includes(`>${team.invitations.revoke}</button>`)).toBe(status === 'pending');
    }
  });

  it('says when there is none', async () => {
    stubTeam();

    await expect(renderPage()).resolves.toContain(team.invitations.empty);
  });

  it('offers every assignable role and not the owner', async () => {
    const html = await renderToHtml(
      createElement(InviteForm, {
        merchantId: MERCHANT_ID,
        onClose: () => {},
      }),
    );

    const offered = [...html.matchAll(/<option value="([^"]*)"/g)].map(([, value]) => value);
    expect(offered).toEqual(['admin', 'developer', 'operations', 'risk_analyst', 'viewer']);
  });
});
