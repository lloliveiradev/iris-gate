import type { Metadata } from 'next';
import { getTranslations } from 'next-intl/server';
import { IrisApiError, type AuditEventPage } from '@iris-gate/sdk-web';
import { NoAccess } from '@/components/dashboard/no-access';
import { Button } from '@/components/ui/button';
import { Card } from '@/components/ui/card';
import { Link } from '@/i18n/routing';
import { authenticatedClient } from '@/lib/api-client';
import { apiErrorCode } from '@/lib/auth/api-outcome';
import { requireDashboardUser, unlessForbidden } from '@/lib/auth/current-user';
import { ActionFilter } from './action-filter';
import {
  auditLogPath,
  parseAuditFilters,
  type AuditFilters,
  type SearchParams,
} from './audit-filters';
import { EventsTable } from './events-table';

const BAD_REQUEST = 400;
const VALIDATION_ERROR = 'validation_error';

interface AuditLogPageProps {
  searchParams: Promise<SearchParams>;
}

type AuditLogLoad =
  { kind: 'ready'; page: AuditEventPage } | { kind: 'forbidden' } | { kind: 'invalid_cursor' };

export async function generateMetadata(): Promise<Metadata> {
  const t = await getTranslations('audit_log');
  return { title: t('title') };
}

export default async function AuditLogPage({ searchParams }: AuditLogPageProps) {
  await requireDashboardUser();
  const filters = parseAuditFilters(await searchParams);
  const result = await loadAuditEvents(filters);
  if (result.kind === 'forbidden') return <NoAccess />;

  const t = await getTranslations('audit_log');
  const { action, cursor } = filters;
  const nextCursor = result.kind === 'ready' ? result.page.next_cursor : null;
  const showPagination = result.kind === 'ready' && Boolean(cursor || nextCursor);

  return (
    <div className="container max-w-6xl space-y-6 px-6 py-8">
      <header className="space-y-1">
        <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
          {t('title')}
        </h1>
        <p className="text-sm text-muted-foreground">{t('description')}</p>
      </header>

      <ActionFilter action={action} />
      <Card className="p-2">
        {result.kind === 'invalid_cursor' ? (
          <div role="status" className="space-y-4 px-6 py-16 text-center">
            <p className="text-sm text-muted-foreground">{t('invalid_cursor')}</p>
            <Button asChild variant="outline" size="sm">
              <Link href={auditLogPath({ action })} prefetch={false}>
                {t('first_page')}
              </Link>
            </Button>
          </div>
        ) : (
          <EventsTable events={result.page.data} />
        )}
      </Card>

      {showPagination && (
        <nav aria-label={t('pagination')} className="flex justify-end gap-2">
          {cursor && (
            <Button asChild variant="outline" size="sm">
              <Link href={auditLogPath({ action })} prefetch={false}>
                {t('first_page')}
              </Link>
            </Button>
          )}
          {nextCursor && (
            <Button asChild variant="outline" size="sm">
              <Link href={auditLogPath({ action, cursor: nextCursor })} prefetch={false}>
                {t('next_page')}
              </Link>
            </Button>
          )}
        </nav>
      )}
    </div>
  );
}

async function loadAuditEvents(filters: AuditFilters): Promise<AuditLogLoad> {
  const client = await authenticatedClient();
  try {
    const page = await unlessForbidden(client.listAuditEvents(filters));
    return page ? { kind: 'ready', page } : { kind: 'forbidden' };
  } catch (err) {
    if (filters.cursor && isValidationError(err)) return { kind: 'invalid_cursor' };
    throw err;
  }
}

function isValidationError(err: unknown): boolean {
  return (
    err instanceof IrisApiError &&
    err.status === BAD_REQUEST &&
    apiErrorCode(err) === VALIDATION_ERROR
  );
}
