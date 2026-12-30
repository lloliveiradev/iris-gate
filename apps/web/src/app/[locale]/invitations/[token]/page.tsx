import { getTranslations } from 'next-intl/server';
import { publicClient } from '@/lib/api-client';
import { isExpired } from '@/lib/auth/token-session';
import { readDashboardSession } from '@/lib/session';
import { AcceptForm } from './accept-form';

// A prerendered page would store the path of each link, and the token in it, on the server.
export const dynamic = 'force-dynamic';

/**
 * Opening the link accepts nothing: mail scanners open it too, and the token works once. No route
 * describes an invitation, so the page cannot name the merchant or the invited address.
 */
export default async function AcceptInvitationPage() {
  const t = await getTranslations('invitation');

  return (
    <>
      <div className="space-y-2">
        <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
          {t('title')}
        </h1>
        <p className="text-sm text-muted-foreground">{t('description')}</p>
      </div>
      <AcceptForm signedInEmail={await signedInEmail()} />
    </>
  );
}

/**
 * Email of the current session, if it works. It does not use `authenticatedClient`, which would
 * redirect to login with the path of this page, and with it the token, in `next`.
 */
async function signedInEmail(): Promise<string | undefined> {
  const session = await readDashboardSession();
  if (!session || isExpired(session, Date.now())) return undefined;
  try {
    const me = await (await publicClient()).withAccessToken(session.accessToken).me();
    return me.principal.email;
  } catch {
    // The page is public: without a known account it still offers the two forms.
    return undefined;
  }
}
