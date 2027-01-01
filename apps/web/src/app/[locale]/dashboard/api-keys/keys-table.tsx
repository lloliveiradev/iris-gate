import { useLocale, useTranslations } from 'next-intl';
import type { ApiKey, ApiKeyStatus } from '@iris-gate/sdk-web';
import { Badge, type BadgeProps } from '@/components/ui/badge';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { formatDateTimeServer } from '@/lib/format';
import { RevokeDialog } from './revoke-dialog';

const STATUS_VARIANT: Record<ApiKeyStatus, BadgeProps['variant']> = {
  active: 'success',
  revoked: 'destructive',
  expired: 'secondary',
};

interface KeysTableProps {
  keys: ApiKey[];
  merchantId: string;
}

export function KeysTable({ keys, merchantId }: KeysTableProps) {
  const t = useTranslations('api_keys');
  const locale = useLocale();

  if (keys.length === 0) {
    return <p className="px-6 py-16 text-center text-sm text-muted-foreground">{t('empty')}</p>;
  }

  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{t('columns.kind')}</TableHead>
          <TableHead>{t('columns.name')}</TableHead>
          <TableHead>{t('columns.prefix')}</TableHead>
          <TableHead>{t('columns.created_at')}</TableHead>
          <TableHead>{t('columns.last_used_at')}</TableHead>
          <TableHead>{t('columns.status')}</TableHead>
          <TableHead>
            <span className="sr-only">{t('columns.actions')}</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {keys.map((keyRow) => (
          <TableRow key={keyRow.id}>
            <TableCell>{t(`kind.${keyRow.kind}`)}</TableCell>
            <TableCell className="font-medium">{keyRow.name}</TableCell>
            <TableCell className="font-mono text-xs">{keyRow.prefix}</TableCell>
            <TableCell>{formatDateTimeServer(locale, keyRow.created_at)}</TableCell>
            <TableCell>
              {keyRow.last_used_at
                ? formatDateTimeServer(locale, keyRow.last_used_at)
                : t('never_used')}
            </TableCell>
            <TableCell>
              <Badge variant={STATUS_VARIANT[keyRow.status]} dot>
                {t(`status.${keyRow.status}`)}
              </Badge>
              {keyRow.status === 'active' && keyRow.expires_at && (
                <p className="mt-1 text-xs text-muted-foreground">
                  {t('expires_at', { date: formatDateTimeServer(locale, keyRow.expires_at) })}
                </p>
              )}
            </TableCell>
            <TableCell className="text-right">
              {keyRow.status === 'active' && (
                <RevokeDialog
                  merchantId={merchantId}
                  keyId={keyRow.id}
                  name={keyRow.name}
                  prefix={keyRow.prefix}
                />
              )}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
