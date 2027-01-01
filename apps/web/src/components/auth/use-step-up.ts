'use client';

import { createElement, useCallback, useEffect, useState, type ReactNode } from 'react';
import type { ActionResult } from '@/lib/auth/api-outcome';
import {
  CLOSED_PROMPT_STATE,
  createStepUpPrompt,
  runWithStepUp,
  type StepUpPromptState,
} from '@/lib/auth/step-up';
import { StepUpDialog } from './step-up-dialog';

interface StepUp {
  /**
   * Runs a Server Action, asking for the password when the API requires it. A user who gives up
   * gets `STEP_UP_CANCELLED`, which the caller should not show as an error.
   */
  run: <T>(action: () => Promise<ActionResult<T>>) => Promise<ActionResult<T>>;
  /** Render it once, anywhere in the component that calls `run`. */
  dialog: ReactNode;
}

export function useStepUp(): StepUp {
  const [state, setState] = useState<StepUpPromptState>(CLOSED_PROMPT_STATE);
  const [prompt] = useState(() => createStepUpPrompt(setState));
  useEffect(() => prompt.mount(), [prompt]);

  const run = useCallback(
    <T>(action: () => Promise<ActionResult<T>>) => runWithStepUp(action, prompt.request),
    [prompt],
  );

  return {
    run,
    dialog: createElement(StepUpDialog, {
      open: state.open,
      generation: state.generation,
      onConfirmed: () => prompt.settle(true, state.generation),
      onCancelled: () => prompt.settle(false, state.generation),
    }),
  };
}
