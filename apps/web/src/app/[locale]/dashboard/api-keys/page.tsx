import type { Metadata } from 'next';
import { getTranslations } from 'next-intl/server';
import { NoAccess } from '@/components/dashboard/no-access';
import { Card } from '@/components/ui/card';
import { authenticatedClient } from '@/lib/api-client';
import { requireDashboardUser, unlessForbidden } from '@/lib/auth/current-user';
import { KeysTable } from './keys-table';
import { PublishableKeyCard } from './publishable-key-card';

export async function generateMetadata(): Promise<Metadata> {
  const t = await getTranslations('api_keys');
  return { title: t('title') };
}

export default async function ApiKeysPage() {
  const me = await requireDashboardUser();
  const client = await authenticatedClient();
  const list = await unlessForbidden(client.listApiKeys());
  if (!list) return <NoAccess />;

  const t = await getTranslations('api_keys');
  const merchantId = me.merchant.id;

  return (
    <div className="container max-w-6xl space-y-6 px-6 py-8">
      <header className="space-y-1">
        <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
          {t('title')}
        </h1>
        <p className="text-sm text-muted-foreground">{t('description')}</p>
      </header>

      <PublishableKeyCard keys={list.data} merchantId={merchantId} />
      <Card className="p-2">
        <KeysTable keys={list.data} merchantId={merchantId} />
      </Card>
    </div>
  );
}
