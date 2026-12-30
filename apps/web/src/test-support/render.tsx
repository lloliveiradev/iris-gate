import { text } from 'node:stream/consumers';
import type { ReactNode } from 'react';
import { NextIntlClientProvider } from 'next-intl';
import {
  AppRouterContext,
  type AppRouterInstance,
} from 'next/dist/shared/lib/app-router-context.shared-runtime';
import { prerenderToNodeStream } from 'react-dom/static';
import messages from '../../messages/en.json';

const idle = () => {};
const idleRouter = {
  back: idle,
  forward: idle,
  refresh: idle,
  push: idle,
  replace: idle,
  prefetch: idle,
} as unknown as AppRouterInstance;

/** Renders a tree to English HTML. Unlike `renderToStaticMarkup`, it waits for async components. */
export async function renderToHtml(tree: ReactNode): Promise<string> {
  const { prelude } = await prerenderToNodeStream(
    <AppRouterContext value={idleRouter}>
      <NextIntlClientProvider locale="en" messages={messages}>
        {tree}
      </NextIntlClientProvider>
    </AppRouterContext>,
  );
  return text(prelude);
}
