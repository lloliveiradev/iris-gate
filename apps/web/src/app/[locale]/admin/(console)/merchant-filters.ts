import type { Route } from 'next';
import type { MerchantStatus } from '@iris-gate/sdk-web';

export const MERCHANT_STATUSES: readonly MerchantStatus[] = ['pending', 'active', 'suspended'];

/** `maxLength` of the `q` parameter of `GET /v1/platform/merchants`. */
export const MAX_SEARCH_LENGTH = 120;

/** Maximum length of the `cursor` parameter of `GET /v1/platform/merchants`. */
export const MAX_CURSOR_LENGTH = 512;

const CONTROL_CHARS = /\p{Cc}/gu;
const CONTROL_OR_WHITESPACE = /[\p{Cc}\s]/u;

/** State of the merchant list, kept in the URL. A missing field is not sent to the API. */
export interface MerchantFilters {
  status?: MerchantStatus;
  q?: string;
  cursor?: string;
}

export type SearchParams = Record<string, string | string[] | undefined>;

/** Reads the filters from the URL. A value the API would refuse as a filter is left out or cut. */
export function parseMerchantFilters(params: SearchParams): MerchantFilters {
  const filters: MerchantFilters = {};
  const status = MERCHANT_STATUSES.find((known) => known === params.status);
  const q = parseSearch(params.q);
  const cursor = parseCursor(params.cursor);
  if (status) filters.status = status;
  if (q) filters.q = q;
  if (cursor) filters.cursor = cursor;
  return filters;
}

/** Path of the list with these filters, without the locale. */
export function merchantsPath({ status, q, cursor }: MerchantFilters): Route {
  const params = new URLSearchParams();
  if (status) params.set('status', status);
  if (q) params.set('q', q);
  if (cursor) params.set('cursor', cursor);
  const query = params.toString();
  return `/admin${query ? `?${query}` : ''}` as Route;
}

function parseSearch(value: string | string[] | undefined): string {
  if (typeof value !== 'string') return '';
  const cleaned = value.replace(CONTROL_CHARS, '').trim();
  return [...cleaned].slice(0, MAX_SEARCH_LENGTH).join('');
}

function parseCursor(value: string | string[] | undefined): string {
  if (typeof value !== 'string') return '';
  if (!value || value.length > MAX_CURSOR_LENGTH || CONTROL_OR_WHITESPACE.test(value)) return '';
  return value;
}
