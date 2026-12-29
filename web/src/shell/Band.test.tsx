import { screen } from '@testing-library/react';
import { expect, it } from 'vitest';

import { defaultBackend, kubeNotFound, renderApp, sreConfig, SRECONFIG_PATH } from '../test/harness';

it.each([
  ['missing', kubeNotFound('sreconfigs "default"'), 'Kaddie isn’t set up yet'],
  ['Halted', sreConfig('Halted'), ''],
])('the pill says whether a stopped Kaddie was ever set up: %s', async (_, answer, title) => {
  renderApp({ path: '/', backend: defaultBackend().on('GET', SRECONFIG_PATH, answer) });
  expect((await screen.findByRole('button', { name: 'Halted' })).title).toBe(title);
});
