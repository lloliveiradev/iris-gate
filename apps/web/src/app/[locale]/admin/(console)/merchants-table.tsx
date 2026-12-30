import { useLocale, useTranslations } from 'next-intl';
import type { Merchant, MerchantStatus } from '@iris-gate/sdk-web';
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

const STATUS_VARIANT: Record<MerchantStatus, BadgeProps['variant']> = {
  pending: 'warning',
  active: 'success',
  suspended: 'destructive',
};

export function MerchantsTable({ merchants }: { merchants: Merchant[] }) {
  const t = useTranslations('admin.merchants');
  const locale = useLocale();

  if (merchants.length === 0) {
    return <p className="px-6 py-16 text-center text-sm text-muted-foreground">{t('empty')}</p>;
  }

  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{t('columns.legal_name')}</TableHead>
          <TableHead>{t('columns.document')}</TableHead>
          <TableHead>{t('columns.contact_email')}</TableHead>
          <TableHead>{t('columns.status')}</TableHead>
          <TableHead>{t('columns.created_at')}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {merchants.map((merchant) => (
          <TableRow key={merchant.id}>
            <TableCell className="font-medium">{merchant.legal_name}</TableCell>
            <TableCell className="font-mono text-xs">{merchant.document}</TableCell>
            <TableCell>{merchant.contact_email}</TableCell>
            <TableCell>
              <Badge variant={STATUS_VARIANT[merchant.status]} dot>
                {t(`status.${merchant.status}`)}
              </Badge>
            </TableCell>
            <TableCell>{formatDateTimeServer(locale, merchant.created_at)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
