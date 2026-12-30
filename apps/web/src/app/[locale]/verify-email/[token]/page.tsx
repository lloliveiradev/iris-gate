import { getTranslations } from 'next-intl/server';
import { AuthShell } from '@/components/site/auth-shell';
import { VerifyForm } from './verify-form';

// A prerendered page would store the token of each link on the server.
export const dynamic = 'force-dynamic';

interface VerifyEmailPageProps {
  params: Promise<{ token: string }>;
}

/** Opening it spends nothing: mail scanners open links, and the token works once. */
export default async function VerifyEmailPage({ params }: VerifyEmailPageProps) {
  const { token } = await params;
  const t = await getTranslations('verify_email');

  return (
    <AuthShell title={t('title')}>
      <VerifyForm token={token} />
    </AuthShell>
  );
}
