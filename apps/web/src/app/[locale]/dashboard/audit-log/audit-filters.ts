import type { Route } from 'next';

/** Actions the API writes today. The API may add one before the dashboard knows it. */
export const AUDIT_ACTIONS = [
  'api_key.created',
  'api_key.rolled',
  'api_key.revoked',
  'member.invited',
  'member.joined',
  'member.role_changed',
  'member.removed',
  'invitation.revoked',
  'merchant.created',
  'merchant.approved',
  'merchant.suspended',
  'merchant.reactivated',
  'merchant.ownership_transferred',
] as const;

export type AuditAction = (typeof AUDIT_ACTIONS)[number];

/** Maximum length of the `cursor` parameter of `GET /v1/audit-events`. */
const MAX_CURSOR_LENGTH = 512;

const CONTROL_OR_WHITESPACE = /[\p{Cc}\s]/u;

/** State of the audit log, kept in the URL. A missing field is not sent to the API. */
export interface AuditFilters {
  action?: AuditAction;
  cursor?: string;
}

export type SearchParams = Record<string, string | string[] | undefined>;

/** Narrows `value` to a known {@link AuditAction}, or returns `undefined` when it is unknown. */
export function findAuditAction(value: unknown): AuditAction | undefined {
  return AUDIT_ACTIONS.find((known) => known === value);
}

/** Reads the filters from the URL and leaves out a value the page does not offer. */
export function parseAuditFilters(params: SearchParams): AuditFilters {
  const filters: AuditFilters = {};
  const action = findAuditAction(params.action);
  const cursor = parseCursor(params.cursor);
  if (action) filters.action = action;
  if (cursor) filters.cursor = cursor;
  return filters;
}

/** Path of the audit log with these filters, without the locale. */
export function auditLogPath({ action, cursor }: AuditFilters): Route {
  const params = new URLSearchParams();
  if (action) params.set('action', action);
  if (cursor) params.set('cursor', cursor);
  const query = params.toString();
  return `/dashboard/audit-log${query ? `?${query}` : ''}` as Route;
}

function parseCursor(value: string | string[] | undefined): string {
  if (typeof value !== 'string') return '';
  if (!value || value.length > MAX_CURSOR_LENGTH || CONTROL_OR_WHITESPACE.test(value)) return '';
  return value;
}
