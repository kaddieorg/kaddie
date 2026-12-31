import { fireEvent, screen, waitFor } from '@testing-library/react';
import { expect, it } from 'vitest';

import { createServices } from '../services';
import { defaultBackend, kubeForbidden, kubeNotFound, renderWithServices, sreConfig, SRECONFIG_PATH } from '../test/harness';
import { AskKaddie, CopyBlock, WhyOff } from './parts';

function draw(el: React.ReactElement, answer: object = sreConfig('Enabled')) {
  const services = createServices({ storage: null, fetchFn: defaultBackend().on('GET', SRECONFIG_PATH, answer).fetch });
  services.tokens.set({ idToken: 'kube-token-123', expiresAtMs: Date.now() + 3_600_000 });
  renderWithServices(el, services);
  const settled = () => waitFor(() => expect(services.data.runState.get().waitingSince).toBeNull());
  return { services, settled };
}

const ask = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Ask Kaddie' });

it.each([
  ['Halted', sreConfig('Halted'), 'Kaddie is halted, so it can’t do this. Settings, General says how to start it again.'],
  ['missing', kubeNotFound('sreconfigs "default"'), 'Kaddie isn’t set up yet, so it can’t do this. Settings, General says how to start it.'],
])('Ask Kaddie is off and says why: %s', async (_, answer, why) => {
  draw(<AskKaddie act="ask" message="Do it." />, answer);
  expect(await screen.findByText(why)).toBeTruthy();
  expect(ask().disabled).toBe(true);
});

it.each([
  ['Enabled', sreConfig('Enabled')],
  ['ExecutionPaused', sreConfig('ExecutionPaused')],
  ['not readable', kubeForbidden('get', 'sreconfigs', 'kaddie.org')],
])('Ask Kaddie writes its message into a new conversation: %s', async (_, answer) => {
  const { services, settled } = draw(<AskKaddie act="ask" message="Do it." />, answer);
  await settled();
  fireEvent.click(ask());
  expect(services.ui.get()).toMatchObject({ drawer: 'ask', askSession: null, drafts: { ask: 'Do it.' } });
});

it('says that a change drafted while changes are paused waits', async () => {
  draw(<WhyOff cant="change this trigger" paused />, sreConfig('ExecutionPaused'));
  expect(await screen.findByText('Changes are paused. Kaddie can still draft a change, and it waits until changes are resumed.')).toBeTruthy();
});

it('copies the whole text', async () => {
  draw(<CopyBlock name="cmd" text={'kubectl apply \\\n  -f -'} />);
  fireEvent.click(screen.getByRole('button', { name: 'Copy' }));
  await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith('kubectl apply \\\n  -f -'));
});
