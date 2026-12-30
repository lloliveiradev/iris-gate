import type { Problem } from './types';

type ProblemBody = Problem | { detail?: string } | null;

export class IrisApiError extends Error {
  /** Stable, machine-readable error code of the problem body (`Problem.code`). */
  public readonly code: string | undefined;

  constructor(
    public readonly status: number,
    public readonly problem: ProblemBody,
    message?: string,
    /** Seconds to wait before retrying, from the `Retry-After` header. */
    public readonly retryAfterSeconds?: number,
  ) {
    super(message ?? IrisApiError.deriveMessage(status, problem));
    this.name = 'IrisApiError';
    this.code = IrisApiError.stringMember(problem, 'code');
  }

  static async fromResponse(res: Response): Promise<IrisApiError> {
    let problem: ProblemBody = null;
    try {
      const ct = res.headers.get('content-type') ?? '';
      if (ct.includes('application/problem+json') || ct.includes('application/json')) {
        problem = (await res.json()) as Problem;
      } else {
        const text = await res.text();
        problem = text ? { detail: text } : null;
      }
    } catch {
      problem = null;
    }
    return new IrisApiError(
      res.status,
      problem,
      undefined,
      parseRetryAfterSeconds(res.headers.get('retry-after')),
    );
  }

  private static deriveMessage(status: number, problem: ProblemBody): string {
    const summary =
      IrisApiError.stringMember(problem, 'detail') || IrisApiError.stringMember(problem, 'title');
    return summary ? `${status}: ${summary}` : `iris api error: ${status}`;
  }

  private static stringMember(problem: ProblemBody, member: string): string | undefined {
    if (!problem || typeof problem !== 'object') return undefined;
    const value = (problem as Record<string, unknown>)[member];
    return typeof value === 'string' ? value : undefined;
  }
}

/** Reads the delay form of `Retry-After`. The API never sends the HTTP-date form. */
function parseRetryAfterSeconds(header: string | null): number | undefined {
  if (header === null || !/^\d+$/.test(header)) return undefined;
  const seconds = Number(header);
  return Number.isSafeInteger(seconds) ? seconds : undefined;
}
