import type { Metadata } from 'next';
import { getTranslations } from 'next-intl/server';
import { NoAccess } from '@/components/dashboard/no-access';
import { authenticatedClient } from '@/lib/api-client';
import { requireDashboardUser, unlessForbidden } from '@/lib/auth/current-user';
import { InvitationsTable } from './invitations-table';
import { InviteDialog } from './invite-dialog';
import { MembersTable } from './members-table';

export async function generateMetadata(): Promise<Metadata> {
  const t = await getTranslations('team');
  return { title: t('title') };
}

export default async function TeamPage() {
  const me = await requireDashboardUser();
  const client = await authenticatedClient();
  const lists = await unlessForbidden(
    Promise.all([client.listMembers(), client.listInvitations()]),
  );
  if (!lists) return <NoAccess />;

  const [{ data: members }, { data: invitations }] = lists;
  const t = await getTranslations('team');
  // The merchant this page shows. An action sent after a switch in another tab is refused.
  const merchantId = me.merchant.id;

  return (
    <div className="container max-w-6xl space-y-8 px-6 py-8">
      <header className="flex flex-wrap items-end justify-between gap-4">
        <div className="space-y-1">
          <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
            {t('title')}
          </h1>
          <p className="text-sm text-muted-foreground">{t('description')}</p>
        </div>
        <InviteDialog merchantId={merchantId} />
      </header>

      <MembersTable
        merchantId={merchantId}
        currentUserId={me.principal.id}
        members={members.filter(({ status }) => status !== 'removed')}
      />
      <InvitationsTable merchantId={merchantId} invitations={invitations} />
    </div>
  );
}
