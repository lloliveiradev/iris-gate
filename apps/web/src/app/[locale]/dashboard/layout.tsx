import type { ReactNode } from 'react';
import { unstable_rethrow } from 'next/navigation';
import { PendingBanner } from '@/components/dashboard/pending-banner';
import { DashboardSidebar } from '@/components/dashboard/sidebar';
import { SuspendedMerchant } from '@/components/dashboard/suspended-merchant';
import { QueryProvider } from '@/components/providers/query-provider';
import {
  isPendingMerchant,
  loadDashboardAccess,
  type DashboardAccess,
} from '@/lib/auth/current-user';

export const dynamic = 'force-dynamic';

export default async function DashboardLayout({ children }: { children: ReactNode }) {
  let access: DashboardAccess;
  try {
    access = await loadDashboardAccess();
  } catch (err) {
    unstable_rethrow(err);
    // `error.tsx` does not catch errors of the layout next to it. The page fails in the same way,
    // because every page calls requireDashboardUser(), and that error it does catch.
    return <main>{children}</main>;
  }
  if (access.kind === 'suspended') return <SuspendedMerchant />;

  return (
    <QueryProvider>
      <div className="flex min-h-screen">
        <DashboardSidebar me={access.me} />
        <main className="flex-1 overflow-x-hidden">
          {isPendingMerchant(access.me) && <PendingBanner />}
          {children}
        </main>
      </div>
    </QueryProvider>
  );
}
