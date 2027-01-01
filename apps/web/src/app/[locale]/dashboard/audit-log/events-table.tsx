import { useLocale, useTranslations } from 'next-intl';
import type { AuditEvent } from '@iris-gate/sdk-web';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { formatDateTimeServer } from '@/lib/format';
import { findAuditAction } from './audit-filters';

export function EventsTable({ events }: { events: AuditEvent[] }) {
  const t = useTranslations('audit_log');
  const locale = useLocale();

  if (events.length === 0) {
    return <p className="px-6 py-16 text-center text-sm text-muted-foreground">{t('empty')}</p>;
  }

  return (
    <Table aria-label={t('title')}>
      <TableHeader>
        <TableRow>
          <TableHead scope="col">{t('columns.occurred_at')}</TableHead>
          <TableHead scope="col">{t('columns.action')}</TableHead>
          <TableHead scope="col">{t('columns.actor')}</TableHead>
          <TableHead scope="col">{t('columns.target')}</TableHead>
          <TableHead scope="col">{t('columns.details')}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {events.map((event) => {
          const action = findAuditAction(event.action);
          return (
            <TableRow key={event.id}>
              <TableCell className="whitespace-nowrap">
                <time dateTime={event.occurred_at}>
                  {formatDateTimeServer(locale, event.occurred_at)}
                </time>
              </TableCell>
              <TableCell className="font-medium">
                {action ? t(`actions.${action}`) : event.action}
              </TableCell>
              <TableCell>
                <div>{t(`actor.${event.actor_type}`)}</div>
                <div className="font-mono text-xs text-muted-foreground">{event.actor_id}</div>
              </TableCell>
              <TableCell className="font-mono text-xs">
                <div>{event.entity_type}</div>
                {event.entity_id && <div className="text-muted-foreground">{event.entity_id}</div>}
              </TableCell>
              <TableCell className="font-mono text-xs">
                <EventData data={event.data} />
              </TableCell>
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

/** Values can hold text a person typed, such as a key name, so they are only ever React text. */
function EventData({ data }: Pick<AuditEvent, 'data'>) {
  const entries = data ? Object.entries(data) : [];
  if (entries.length === 0) return null;

  return (
    <ul>
      {entries.map(([field, value]) => (
        <li key={field} className="max-w-md break-words">
          {`${field}: ${typeof value === 'string' ? value : JSON.stringify(value)}`}
        </li>
      ))}
    </ul>
  );
}
