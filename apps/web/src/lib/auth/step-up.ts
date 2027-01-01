import type { ActionResult } from './api-outcome';

const REAUTHENTICATION_REQUIRED = 'reauthentication_required';

/** Code of an action the user gave up on at the password prompt. It is not an error to show. */
export const STEP_UP_CANCELLED = 'cancelled';

/**
 * Runs an action and, when the API wants a recent password, asks for it and repeats the action
 * once. The API refuses before it changes anything, so the repetition cannot apply the action
 * twice. A second refusal is returned: asking again could loop forever.
 */
export async function runWithStepUp<T>(
  action: () => Promise<ActionResult<T>>,
  confirmIdentity: () => Promise<boolean>,
): Promise<ActionResult<T>> {
  const result = await action();
  if (result.ok || result.code !== REAUTHENTICATION_REQUIRED) return result;
  if (!(await confirmIdentity())) return { ok: false, code: STEP_UP_CANCELLED };
  return action();
}

/** State of the shared step-up dialog. `generation` rises each time the dialog opens. */
export interface StepUpPromptState {
  open: boolean;
  generation: number;
}

/** Initial state before any action has asked for step-up. */
export const CLOSED_PROMPT_STATE: StepUpPromptState = { open: false, generation: 0 };

/** The open question "is it you?", shared by every action that waits for the same dialog. */
export interface StepUpPrompt {
  /** Call it when the component mounts. The returned cleanup cancels whoever is still waiting. */
  mount(): () => void;
  /** Opens the dialog and waits for the answer: `true` when the user confirmed the password. */
  request(): Promise<boolean>;
  /**
   * Closes the dialog and answers everyone who waits for `generation`. Stale calls from an earlier
   * open are ignored so a late answer cannot settle a newer prompt.
   */
  settle(confirmed: boolean, generation: number): void;
}

export function createStepUpPrompt(setState: (state: StepUpPromptState) => void): StepUpPrompt {
  let mounted = false;
  let open = false;
  let generation = 0;
  let waiting: ((confirmed: boolean) => void)[] = [];

  function close(confirmed: boolean): void {
    const answered = waiting;
    waiting = [];
    if (open) {
      open = false;
      setState({ open: false, generation });
    }
    answered.forEach((answer) => answer(confirmed));
  }

  return {
    mount() {
      mounted = true;
      return () => {
        mounted = false;
        close(false);
      };
    },
    request() {
      // Without a dialog on the page nobody could answer, and the action would wait forever.
      if (!mounted) return Promise.resolve(false);
      return new Promise((resolve) => {
        waiting.push(resolve);
        if (!open) {
          open = true;
          generation += 1;
          setState({ open: true, generation });
        }
      });
    },
    settle(confirmed, targetGeneration) {
      if (!open || targetGeneration !== generation) return;
      close(confirmed);
    },
  };
}
