import { getTranslations } from 'next-intl/server';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Link } from '@/i18n/routing';
import { loadPlatformData } from '@/lib/auth/platform-user';
import {
  MAX_SEARCH_LENGTH,
  MERCHANT_STATUSES,
  merchantsPath,
  parseMerchantFilters,
  type SearchParams,
} from './merchant-filters';
import { MerchantsTable } from './merchants-table';
import { NoAccess } from './no-access';

interface MerchantsPageProps {
  searchParams: Promise<SearchParams>;
}

export default async function MerchantsPage({ searchParams }: MerchantsPageProps) {
  const filters = parseMerchantFilters(await searchParams);
  const result = await loadPlatformData((client) => client.listPlatformMerchants(filters));
  if (result.kind === 'forbidden') return <NoAccess />;

  const t = await getTranslations('admin.merchants');
  const { status, q, cursor } = filters;
  const { data: merchants, next_cursor: nextCursor } = result.data;

  return (
    <div className="container mx-auto space-y-6 px-6 py-10">
      <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
        {t('title')}
      </h1>

      {/* A GET form: it replaces the query of this page, so a new filter starts at the first page.
          The key resets the fields when a link changes the filters. */}
      <form key={merchantsPath({ status, q })} className="flex flex-wrap items-end gap-3">
        <div className="space-y-2">
          <Label htmlFor="q">{t('search_label')}</Label>
          <Input id="q" name="q" type="search" defaultValue={q} maxLength={MAX_SEARCH_LENGTH} />
        </div>
        <div className="space-y-2">
          <Label htmlFor="status">{t('status_label')}</Label>
          <select
            id="status"
            name="status"
            defaultValue={status ?? ''}
            className="flex h-9 rounded-md border border-input bg-background px-3 text-sm shadow-xs focus-visible:border-ring focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50"
          >
            <option value="">{t('status_all')}</option>
            {MERCHANT_STATUSES.map((value) => (
              <option key={value} value={value}>
                {t(`status.${value}`)}
              </option>
            ))}
          </select>
        </div>
        <Button type="submit" variant="outline">
          {t('apply')}
        </Button>
      </form>

      <div className="rounded-md border">
        <MerchantsTable merchants={merchants} />
      </div>

      <div className="flex justify-end gap-2">
        {cursor && (
          <Button asChild variant="outline" size="sm">
            <Link href={merchantsPath({ status, q })} prefetch={false}>
              {t('first_page')}
            </Link>
          </Button>
        )}
        {nextCursor && (
          <Button asChild variant="outline" size="sm">
            <Link href={merchantsPath({ status, q, cursor: nextCursor })} prefetch={false}>
              {t('next_page')}
            </Link>
          </Button>
        )}
      </div>
    </div>
  );
}
