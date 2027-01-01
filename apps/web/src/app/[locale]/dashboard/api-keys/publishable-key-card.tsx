import { useLocale, useTranslations } from 'next-intl';
import type { ApiKey } from '@iris-gate/sdk-web';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { CopyButton } from '@/components/ui/copy-button';
import { formatDateTimeServer } from '@/lib/format';

interface PublishableKeyCardProps {
  keys: ApiKey[];
  merchantId: string;
}

/** Shows every publishable key that works. There are two while one replaces the other. */
export function PublishableKeyCard({ keys, merchantId }: PublishableKeyCardProps) {
  const t = useTranslations('api_keys');
  const locale = useLocale();
  const usable = keys.filter(({ kind, status }) => kind === 'publishable' && status === 'active');

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('publishable.title')}</CardTitle>
        <CardDescription>{t('publishable.description')}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        {usable.map(({ id, name, prefix, publishable_key: value, expires_at: expiresAt }) => (
          <div key={id} className="space-y-1">
            <p className="text-sm font-medium">{name}</p>
            {value && (
              <CopyableCode
                value={value}
                ariaLabel={t('publishable.copy_key_label', { name, prefix })}
              />
            )}
            {expiresAt && (
              <p className="text-xs text-muted-foreground">
                {t('expires_at', { date: formatDateTimeServer(locale, expiresAt) })}
              </p>
            )}
          </div>
        ))}
        {usable.length === 0 && (
          <div className="space-y-2 text-sm">
            <p className="font-medium">{t('publishable.none')}</p>
            <p className="text-muted-foreground">{t('publishable.how_to_create')}</p>
            <CopyableCode
              value={createCommand(merchantId)}
              ariaLabel={t('publishable.copy_command_label')}
            />
          </div>
        )}
      </CardContent>
    </Card>
  );
}

function CopyableCode({ value, ariaLabel }: { value: string; ariaLabel: string }) {
  const t = useTranslations('api_keys');

  return (
    <div className="flex flex-wrap items-center gap-3">
      <code className="min-w-0 rounded-md border bg-muted/40 px-3 py-1.5 font-mono text-xs break-all select-all">
        {value}
      </code>
      <CopyButton value={value} label={t('copy')} copiedLabel={t('copied')} ariaLabel={ariaLabel} />
    </div>
  );
}

/** The dashboard cannot create keys yet (task 09.19), so the operator CLI is the way to get one. */
function createCommand(merchantId: string): string {
  return `make irisctl ARGS="issue-api-key --merchant-id ${merchantId} --kind publishable --name web"`;
}
