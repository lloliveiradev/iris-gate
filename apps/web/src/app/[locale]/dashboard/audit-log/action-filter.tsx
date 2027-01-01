import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Label } from '@/components/ui/label';
import { AUDIT_ACTIONS, type AuditAction } from './audit-filters';

/**
 * A GET form: it replaces the query of the page, so a new filter starts at the first page. The key
 * resets the field when a link changes the filter.
 */
export function ActionFilter({ action }: { action: AuditAction | undefined }) {
  const t = useTranslations('audit_log');

  return (
    <form key={action ?? ''} className="flex flex-wrap items-end gap-3">
      <div className="space-y-2">
        <Label htmlFor="action">{t('action_label')}</Label>
        <select
          id="action"
          name="action"
          defaultValue={action ?? ''}
          className="flex h-9 rounded-md border border-input bg-background px-3 text-sm shadow-xs focus-visible:border-ring focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50"
        >
          <option value="">{t('action_all')}</option>
          {AUDIT_ACTIONS.map((value) => (
            <option key={value} value={value}>
              {t(`actions.${value}`)}
            </option>
          ))}
        </select>
      </div>
      <Button type="submit" variant="outline">
        {t('apply')}
      </Button>
    </form>
  );
}
