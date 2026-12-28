// @vitest-environment node
/* What the page says about its reading, from a whole read of the fake API of test/fakeCluster.ts. */
import { describe, expect, it } from 'vitest';

import { fakeCluster, firstRead, type FakeControl } from '../test/fakeCluster';
import { emptyOf, headNotes, notesOf, progressLine } from './states';
import type { ClusterSnapshot } from './store';
import { kindId } from './types';
import { NOTHING_HERE } from './words';

async function read(control: FakeControl = {}) {
  const fake = fakeCluster(control);
  const { value, stop } = await firstRead(fake.store);
  return { ...fake, value, stop };
}

const snapshot = async (control: FakeControl) => {
  const { value, stop } = await read(control);
  stop();
  return value;
};

const said = (s: ClusterSnapshot) => notesOf(s).map((n) => [n.column, n.text]);

describe('the lines in the column heads', () => {
  it('are none when everything was read', async () => {
    const s = await snapshot({});
    expect(notesOf(s)).toEqual([]);
    expect(s.staleAt).toBeNull();
  });

  it('name the verb, the kind and the namespace of what may not be listed, with no Retry', async () => {
    const s = await snapshot({ forbid: ['pods'], forbidIn: { configmaps: ['bank'] } });
    expect(said(s)).toEqual([
      ['pod', 'You can’t list pods in this cluster.'],
      ['cfg', 'You can’t list configmaps in bank.'],
    ]);
    expect(notesOf(s).every((n) => n.retry === null)).toBe(true);
  });

  it('put the kinds of one column in one line', async () => {
    const s = await snapshot({ forbid: ['roles.rbac.authorization.k8s.io', 'rolebindings.rbac.authorization.k8s.io'] });
    expect(said(s)).toEqual([['acc', 'You can’t list roles or rolebindings in this cluster.']]);
  });

  it('offer Retry for a failed kind, which reads that kind again', async () => {
    const { store, state, value, stop } = await read({ fail: ['services'] });
    expect(notesOf(value)).toEqual([{ column: 'net', text: 'Couldn’t read services.', retry: [kindId('', 'Service')] }]);
    state.cluster = {};
    await store.retry(kindId('', 'Service'));
    expect(notesOf(store.resource.get().value!)).toEqual([]);
    stop();
  });
});

describe('a refresh that fails', () => {
  it('keeps the objects, sets when they were last read whole, and adds no line of its own', async () => {
    const { store, state, value, stop } = await read();
    state.cluster = { fail: ['services'] };
    await store.resource.refresh();
    const after = store.resource.get().value!;
    expect(after.model.objects.size).toBe(value.model.objects.size);
    expect(after.staleAt).not.toBeNull();
    expect(notesOf(after)).toEqual([]);
    state.cluster = {};
    await store.resource.refresh();
    expect(store.resource.get().value!.staleAt).toBeNull();
    stop();
  });
});

describe('a page with nothing on it', () => {
  it('says there is no namespace to look in, and nothing else', async () => {
    const s = await snapshot({ noNamespaceList: true, noClusterWide: true });
    /* The waiting changes are not part of this read, so nothing is drawn. */
    expect(emptyOf(s, [])).toEqual({ text: NOTHING_HERE.noNamespaces, notes: [], showAll: false });
    expect(headNotes(s, [])).toEqual([]);
  });

  it('names the namespaces picked and offers all of them', async () => {
    const s = await snapshot({});
    expect(emptyOf(s, ['nothing-here'])).toMatchObject({ text: 'No objects in nothing-here.', showAll: true });
    expect(emptyOf(s, ['bank'])).toBeNull();
    expect(emptyOf(s, [])).toBeNull();
  });
});

describe('the progress line', () => {
  it('says it is reading before any page arrives, and still reading after ten seconds', () => {
    expect(progressLine(undefined, false)).toBe(NOTHING_HERE.reading);
    expect(progressLine(undefined, true)).toBe(NOTHING_HERE.stillReading);
  });
});
