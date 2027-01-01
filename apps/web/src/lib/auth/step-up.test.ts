import { describe, expect, it, vi } from 'vitest';
import type { ActionResult } from './api-outcome';
import {
  CLOSED_PROMPT_STATE,
  createStepUpPrompt,
  runWithStepUp,
  type StepUpPromptState,
} from './step-up';

const REFUSED: ActionResult<string> = { ok: false, code: 'reauthentication_required' };
const DONE: ActionResult<string> = { ok: true, data: 'done' };

/** An action that gives one answer per call and fails the test when it is called once too often. */
function actionAnswering(...answers: ActionResult<string>[]) {
  return vi.fn(async () => {
    const answer = answers.shift();
    if (!answer) throw new Error('the action ran too many times');
    return answer;
  });
}

async function flushMicrotasks(): Promise<void> {
  await Promise.resolve();
  await Promise.resolve();
}

describe('runWithStepUp', () => {
  it('STP1 repeats the action once after the user confirms', async () => {
    const action = actionAnswering(REFUSED, DONE);
    const confirmIdentity = vi.fn(async () => true);

    await expect(runWithStepUp(action, confirmIdentity)).resolves.toEqual(DONE);
    expect(action).toHaveBeenCalledTimes(2);
    expect(confirmIdentity).toHaveBeenCalledOnce();
  });

  it('STP2 returns a second refusal instead of asking again', async () => {
    const action = actionAnswering(REFUSED, REFUSED);
    const confirmIdentity = vi.fn(async () => true);

    await expect(runWithStepUp(action, confirmIdentity)).resolves.toEqual(REFUSED);
    expect(action).toHaveBeenCalledTimes(2);
    expect(confirmIdentity).toHaveBeenCalledOnce();
  });

  it('STP3 does not repeat the action when the user cancels', async () => {
    const action = actionAnswering(REFUSED);

    await expect(runWithStepUp(action, async () => false)).resolves.toEqual({
      ok: false,
      code: 'cancelled',
    });
    expect(action).toHaveBeenCalledOnce();
  });

  it.each<[string, ActionResult<string>]>([
    ['a success', DONE],
    ['another failure', { ok: false, code: 'rate_limited', retryAfterSeconds: 30 }],
  ])('returns %s without asking for the password', async (_case, answer) => {
    const action = actionAnswering(answer);
    const confirmIdentity = vi.fn(async () => true);

    await expect(runWithStepUp(action, confirmIdentity)).resolves.toEqual(answer);
    expect(action).toHaveBeenCalledOnce();
    expect(confirmIdentity).not.toHaveBeenCalled();
  });

  it('does not repeat an action whose answer was lost', async () => {
    const action = vi.fn(async (): Promise<ActionResult> => {
      throw new TypeError('fetch failed');
    });

    await expect(runWithStepUp(action, async () => true)).rejects.toThrow('fetch failed');
    expect(action).toHaveBeenCalledOnce();
  });
});

describe('createStepUpPrompt', () => {
  function mountedPrompt() {
    let current: StepUpPromptState = CLOSED_PROMPT_STATE;
    const setState = vi.fn<(state: StepUpPromptState) => void>((next) => {
      current = next;
    });
    const prompt = createStepUpPrompt(setState);
    return {
      prompt,
      setState,
      state: () => current,
      unmount: prompt.mount(),
    };
  }

  it.each([true, false])('opens, then closes with the answer %s', async (confirmed) => {
    const { prompt, setState, state } = mountedPrompt();

    const answer = prompt.request();
    expect(setState).toHaveBeenLastCalledWith({ open: true, generation: 1 });
    prompt.settle(confirmed, state().generation);

    await expect(answer).resolves.toBe(confirmed);
    expect(setState).toHaveBeenLastCalledWith({ open: false, generation: 1 });
  });

  it('answers every action that waits for the same dialog', async () => {
    const { prompt, setState, state } = mountedPrompt();

    const answers = Promise.all([prompt.request(), prompt.request()]);
    expect(setState).toHaveBeenCalledOnce();
    expect(state()).toEqual({ open: true, generation: 1 });
    prompt.settle(true, state().generation);

    await expect(answers).resolves.toEqual([true, true]);
  });

  it('asks again after an earlier answer with a new generation', async () => {
    const { prompt, state } = mountedPrompt();
    const first = prompt.request();
    const firstGeneration = state().generation;
    prompt.settle(true, firstGeneration);
    await first;

    const second = prompt.request();
    const secondGeneration = state().generation;
    expect(secondGeneration).toBeGreaterThan(firstGeneration);
    prompt.settle(false, secondGeneration);

    await expect(second).resolves.toBe(false);
  });

  it('ignores a stale confirmation after a second prompt opens', async () => {
    const { prompt, setState, state } = mountedPrompt();

    const first = prompt.request();
    const firstGeneration = state().generation;
    prompt.settle(false, firstGeneration);
    await expect(first).resolves.toBe(false);

    const second = prompt.request();
    const secondGeneration = state().generation;
    setState.mockClear();

    prompt.settle(true, firstGeneration);
    expect(setState).not.toHaveBeenCalled();

    prompt.settle(false, secondGeneration);
    await expect(second).resolves.toBe(false);
  });

  it('ignores a stale cancellation after a second prompt opens', async () => {
    const { prompt, setState, state } = mountedPrompt();

    const first = prompt.request();
    const firstGeneration = state().generation;
    prompt.settle(false, firstGeneration);
    await expect(first).resolves.toBe(false);

    const second = prompt.request();
    const secondGeneration = state().generation;
    setState.mockClear();

    prompt.settle(false, firstGeneration);
    expect(setState).not.toHaveBeenCalled();

    prompt.settle(true, secondGeneration);
    await expect(second).resolves.toBe(true);
  });

  it('ignores a late settlement after the prompt has already closed', async () => {
    const { prompt, setState, state } = mountedPrompt();

    const first = prompt.request();
    const firstGeneration = state().generation;
    prompt.settle(false, firstGeneration);
    await expect(first).resolves.toBe(false);
    setState.mockClear();

    prompt.settle(true, firstGeneration);
    expect(setState).not.toHaveBeenCalled();
  });

  it('keeps a reopened action waiting when a stale confirmation arrives', async () => {
    const { prompt, state } = mountedPrompt();
    const firstAction = actionAnswering(REFUSED, DONE);
    const secondAction = actionAnswering(REFUSED, DONE);

    const firstRun = runWithStepUp(firstAction, prompt.request);
    await flushMicrotasks();
    const firstGeneration = state().generation;
    expect(state().open).toBe(true);

    prompt.settle(false, firstGeneration);
    await expect(firstRun).resolves.toEqual({ ok: false, code: 'cancelled' });
    expect(firstAction).toHaveBeenCalledOnce();

    const secondRun = runWithStepUp(secondAction, prompt.request);
    await flushMicrotasks();
    const secondGeneration = state().generation;
    expect(state().open).toBe(true);
    expect(secondGeneration).toBeGreaterThan(firstGeneration);

    // Late confirmation from the first open must not settle or repeat the second action.
    prompt.settle(true, firstGeneration);
    await flushMicrotasks();
    expect(secondAction).toHaveBeenCalledOnce();
    expect(state().open).toBe(true);

    prompt.settle(false, secondGeneration);
    await expect(secondRun).resolves.toEqual({ ok: false, code: 'cancelled' });
    expect(secondAction).toHaveBeenCalledOnce();
  });

  it('STP3 cancels when the page goes away with the dialog open', async () => {
    const { prompt, unmount } = mountedPrompt();

    const answer = prompt.request();
    unmount();

    await expect(answer).resolves.toBe(false);
  });

  it('STP3 cancels at once when the page is already gone', async () => {
    const { prompt, setState, unmount } = mountedPrompt();
    unmount();
    setState.mockClear();

    await expect(prompt.request()).resolves.toBe(false);
    expect(setState).not.toHaveBeenCalled();
  });

  it('works again after React remounts the component, as strict mode does', async () => {
    const { prompt, state, unmount } = mountedPrompt();
    unmount();
    prompt.mount();

    const answer = prompt.request();
    prompt.settle(true, state().generation);

    await expect(answer).resolves.toBe(true);
  });
});
