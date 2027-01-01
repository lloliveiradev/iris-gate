import { CirclePlus, LayoutDashboard, ListChecks, ScrollText, type LucideIcon } from 'lucide-react';

export interface NavEntry {
  href: string;
  /** Full message key, so a page can reuse the title of its own namespace (`team.title`). */
  labelKey: string;
  icon: LucideIcon;
  /** Permission of `/v1/me` that shows the entry. Without one, every user sees it. */
  permission?: string;
}

export const navEntries: readonly NavEntry[] = [
  { href: '/dashboard', labelKey: 'dashboard.sidebar.nav.overview', icon: LayoutDashboard },
  {
    href: '/dashboard/payment-intents',
    labelKey: 'dashboard.sidebar.nav.payment_intents',
    icon: ListChecks,
    permission: 'payments.read',
  },
  {
    href: '/dashboard/payment-intents/new',
    labelKey: 'dashboard.sidebar.nav.new_intent',
    icon: CirclePlus,
    permission: 'payments.write',
  },
  {
    href: '/dashboard/audit-log',
    labelKey: 'audit_log.title',
    icon: ScrollText,
    permission: 'logs.read',
  },
];
