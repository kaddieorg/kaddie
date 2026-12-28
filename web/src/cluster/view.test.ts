// @vitest-environment node
/* The rules of the Cluster page's view that are not pixels: what folds, what each zoom level draws, how the
   camera moves over a grid and a graph, where the keys go, and what the grid, a graph, a card and the find box
   show of a cluster that was read. */
import { beforeAll, describe, expect, it } from 'vitest';

import { objectKey, type ObjectKey } from '../routes';
import { fakeCluster, firstRead } from '../test/fakeCluster';
import { cardOf, type CardContext } from './cards';
import {
  anchorOf,
  columnHeads,
  fitCamera,
  keepAnchor,
  openingCamera,
  onScreen,
  pan,
  resetCamera,
  revealCamera,
  rowCamera,
  rowHeads,
  sameGeometry,
  scrollbarOf,
  scrollTo,
  visibleRows,
  visibleTiles,
  wheelZoomFactor,
  zoomAt,
  isZoomed,
} from './camera';
import { matchNames } from './find';
import { focusLine, graphLayout } from './graph';
import { GAP, gridLayout, rowFed, scope, TILE_W, type GridLayout } from './grid';
import { followTile, neighbourTile, pageCamera } from './keys';
import { cardLevel, cardParts, levelOf } from './levels';
import { familyOf } from './links';
import { usesOf, type ClusterModel } from './model';
import { fedOf, fold, FOLD, isStack, stackCard, stackRows } from './stacks';
import type { ClusterSnapshot } from './store';
import { kindId, type ClusterObject, type Meta } from './types';

const DESKTOP = { width: 1440, height: 848 };
const PHONE = { width: 390, height: 792 };

function pod(name: string, namespace = 'a', owner = 'web'): ClusterObject {
  const meta = {
    uid: name,
    resourceVersion: '1',
    name,
    namespace,
    labels: {},
    owner: { group: 'apps', kind: 'ReplicaSet', name: owner },
    created: null,
    edited: null,
    generation: 1,
    revision: '',
    isDefault: false,
  };
  return {
    key: objectKey({ group: '', kind: 'Pod', namespace, name }),
    kindId: kindId('', 'Pod'),
    group: '',
    kind: 'Pod',
    namespace,
    name,
    short: 'po',
    column: 'pod',
    order: 1,
    labels: {},
    owner: null,
    detail: { level: 'meta', meta },
  };
}
const many = (n: number, owner = 'web') => Array.from({ length: n }, (_, i) => pod(`${owner}-${i}`, 'a', owner));
const rule = { cap: FOLD.matrix, kindCap: FOLD.cell, kindKey: (o: ClusterObject) => `${o.kindId}:${o.namespace}/*` };
const sizes = (objects: ClusterObject[], extra = {}) =>
  fold(objects, { ...rule, ...extra }).tiles.map((t) => (isStack(t) ? t.members.length : 1));

describe('stacks', () => {
  it('folds more than 20 alike, not 20', () => {
    expect(sizes(many(20))).toHaveLength(20);
    expect(sizes(many(21))).toEqual([21]);
  });

  it('then folds more than 40 single cards of one kind, whatever owns them, and leaves the first stacks alone', () => {
    const singles = [...many(20, 'x'), ...many(20, 'y'), ...many(1, 'z')];
    const folded = fold([...many(30, 'big'), ...singles], rule);
    expect(folded.tiles.map((t) => isStack(t) && [t.members.length, t.mixed, t.name])).toEqual([
      [30, false, 'big'],
      [41, true, 'in a'],
    ]);
  });

  it('never folds the clicked object, and keeps the clicked stack whole', () => {
    const objects = many(22);
    expect(sizes(objects, { pin: objects[0]!.key })).toEqual([1, 21]);
    const members = new Set(objects.slice(0, 3).map((o) => o.key));
    expect(sizes(objects, { forced: { key: 'pile:x', members, mixed: false } })).toEqual([...Array<number>(19).fill(1), 3]);
  });

  it('folds a hundred nodes, which have no owner, and a thousand pods into one card each', () => {
    const nodes = many(100).map((o) => ({ ...o, namespace: '', detail: { level: 'meta' as const, meta: { ...(o.detail as { meta: Meta }).meta, namespace: '', owner: null } } }));
    expect(fold(nodes, rule).tiles.map((t) => isStack(t) && [t.members.length, t.name])).toEqual([[100, 'in the cluster']]);
    expect(sizes(many(1000))).toEqual([1000]);
  });
});

describe('zoom levels', () => {
  it('adds, in order, the short name, the name, the status, the facts and the events', () => {
    expect([39, 40, 88, 150, 236, 336].map(levelOf)).toEqual([0, 1, 2, 3, 4, 5]);
    const at = (width: number) => cardParts({ level: levelOf(width), active: true, selected: false, fed: 0, rollingChange: false, present: true, workload: true });
    expect(at(30)).toMatchObject({ shortName: false, name: false });
    expect(at(50)).toMatchObject({ shortName: true, name: false });
    expect(at(100)).toMatchObject({ name: true, status: false });
    expect(at(200)).toMatchObject({ status: true, bars: true, facts: false });
    expect(at(250)).toMatchObject({ facts: true, events: 0, chatButton: true });
    expect(at(400)).toMatchObject({ events: 3, footer: true });
    /* A stack keeps its label while there is room for it. */
    expect(cardLevel({ width: 60, tiles: 2, otherSelected: false, stack: true })).toBe(1);
  });
});

/* The grid widens a column for its title only when its height holds it, and leaves a title cut only when the
   columns cannot all fit. The small cluster as read does neither, so this adds four namespaces to it, and nine
   ConfigMaps and one custom object to every namespace. */
function crowded(m: ClusterModel): ClusterModel {
  const objects = [...m.objects.values()];
  const base = objects.find((o) => o.kind === 'ConfigMap')!;
  const spaces = new Set([...objects.flatMap((o) => o.namespace || []), 'r1', 'r2', 'r3', 'r4']);
  const extra = [...spaces].flatMap((namespace) =>
    Array.from({ length: 10 }, (_, i): ClusterObject => {
      const name = `more-${i}`;
      return { ...base, namespace, name, column: i ? 'cfg' : 'ext', key: objectKey({ group: '', kind: 'ConfigMap', namespace, name }) };
    }),
  );
  return { ...m, objects: new Map([...objects, ...extra].map((o) => [o.key, o])) };
}

describe('the camera and the keys', () => {
  let small: ClusterModel;
  let big: ClusterModel;
  let grid: GridLayout;
  let deep: GridLayout;
  beforeAll(async () => {
    const read = async (isMany: boolean) => {
      const { value, stop } = await firstRead(fakeCluster({ many: isMany }).store);
      stop();
      return value.model;
    };
    [small, big] = [await read(false), await read(true)];
    grid = gridLayout(small, { picked: [], viewport: DESKTOP });
    deep = gridLayout(big, { picked: [], viewport: DESKTOP });
  });

  const rowsOn = (layout: GridLayout, c: ReturnType<typeof fitCamera>, viewport = DESKTOP) =>
    visibleRows(layout, viewport, c)
      .filter((r) => r.y * c.k + c.y < viewport.height && (r.y + r.h) * c.k + c.y > layout.inset.t)
      .map((r) => r.namespace);

  it('seven namespaces fit, so there is no scrollbar and scrolling has nowhere to go', () => {
    const c = fitCamera(grid, DESKTOP);
    expect(grid.deep).toBe(false);
    expect(scrollbarOf(grid, DESKTOP, c)).toBeNull();
    expect(pan(grid, DESKTOP, c, -200, -200)).toEqual(c);
    expect(isZoomed(grid, DESKTOP, c)).toBe(false);
  });

  it('a pinch or Ctrl and the wheel zoom about the pointer; a zoomed view scrolls down and sideways', () => {
    expect(wheelZoomFactor(-10, 0)).toBeGreaterThan(1);
    expect(wheelZoomFactor(10, 0)).toBeLessThan(1);
    expect(wheelZoomFactor(-10_000, 0)).toBe(wheelZoomFactor(-240, 0));
    const fit = fitCamera(grid, DESKTOP);
    const near = zoomAt(grid, DESKTOP, fit, 3, 400, 400);
    expect(near.k).toBeCloseTo(fit.k * 3);
    expect(isZoomed(grid, DESKTOP, near)).toBe(true);
    const moved = pan(grid, DESKTOP, near, -100, -100);
    expect([moved.x, moved.y]).toEqual([near.x - 100, near.y - 100]);
    expect(zoomAt(grid, DESKTOP, fit, 1000).k).toBeLessThanOrEqual(Math.max(grid.maxZoom, fit.k));
    expect(resetCamera(grid, DESKTOP, near)).toEqual(fit);
  });

  it('two hundred namespaces scroll, and the first screen shows the first ones only', () => {
    const c = openingCamera(deep, DESKTOP);
    const shown = rowsOn(deep, c);
    expect(shown[0]).toBe('');
    expect(shown.length).toBeLessThan(30);
    expect(visibleTiles(deep, DESKTOP, c).length).toBeLessThan(deep.rects.size / 4);
    expect(scrollbarOf(deep, DESKTOP, c)).toMatchObject({ percent: 0, first: '' });
  });

  it('End goes to the last namespace, Home back to the top, Page Down a screen', () => {
    const top = fitCamera(deep, DESKTOP);
    const end = pageCamera(deep, DESKTOP, top, 'End')!;
    expect(rowsOn(deep, end).at(-1)).toBe('team-192');
    expect(scrollbarOf(deep, DESKTOP, end)!.percent).toBe(100);
    expect(pageCamera(deep, DESKTOP, end, 'Home')).toEqual(top);
    const page = pageCamera(deep, DESKTOP, top, 'PageDown')!;
    expect(top.y - page.y).toBeCloseTo((DESKTOP.height - deep.inset.t - deep.inset.b) * 0.85);
    expect(pageCamera(deep, DESKTOP, top, 'a')).toBeNull();
    expect(pageCamera(grid, DESKTOP, top, 'End')).toBeNull();
  });

  it('zoomed in on a grid that scrolls, fit goes back to the width and keeps the place', () => {
    const end = pageCamera(deep, DESKTOP, fitCamera(deep, DESKTOP), 'End')!;
    const back = resetCamera(deep, DESKTOP, zoomAt(deep, DESKTOP, end, 2));
    expect(back.k).toBeCloseTo(end.k);
    expect(scrollbarOf(deep, DESKTOP, back)!.percent).toBeGreaterThan(90);
  });

  it('dragging the thumb scrolls and names the namespace at the top edge', () => {
    const top = fitCamera(deep, DESKTOP);
    const bar = scrollbarOf(deep, DESKTOP, top)!;
    const half = scrollTo(deep, DESKTOP, top, (bar.height - bar.thumb) / 2);
    const after = scrollbarOf(deep, DESKTOP, half)!;
    expect(after.percent).toBe(50);
    expect(rowsOn(deep, half)).toContain(after.first);
    expect(after.first).not.toBe('');
  });

  it('a namespace can be jumped to by name', () => {
    const c = rowCamera(deep, DESKTOP, 'team-192')!;
    expect(rowsOn(deep, c)).toContain('team-192');
    expect(rowCamera(deep, DESKTOP, 'nowhere')).toBeNull();
    const key = deep.rows.at(-1)!.tiles[0]!;
    const shown = revealCamera(deep, DESKTOP, fitCamera(deep, DESKTOP), [key]);
    expect(onScreen(deep.rects.get(key)!, shown).y).toBeLessThan(DESKTOP.height);
  });

  it('labels stay apart, at the top, after scrolling, at the end and on a phone', () => {
    const phone = gridLayout(big, { picked: [], viewport: PHONE });
    const cases = [
      [deep, DESKTOP, 40],
      [phone, PHONE, 16],
    ] as const;
    for (const [layout, viewport, height] of cases) {
      const top = fitCamera(layout, viewport);
      for (const c of [top, pan(layout, viewport, top, 0, -1234), pageCamera(layout, viewport, top, 'End')!]) {
        const ys = rowHeads(layout, viewport, c, () => height - 4)
          .filter((h) => !h.hidden)
          .map((h) => h.y);
        expect(ys.length).toBeGreaterThan(1);
        for (let i = 1; i < ys.length; i++) expect(ys[i]! - ys[i - 1]!).toBeGreaterThanOrEqual(height - 4);
      }
    }
    expect(phone.deep).toBe(true);
    const down = pan(phone, PHONE, fitCamera(phone, PHONE), 0, -600);
    expect(rowsOn(phone, down, PHONE)[0]).not.toBe('');
  });

  it('column titles stay with their columns, on a wide screen only', () => {
    const heads = columnHeads(grid, DESKTOP, fitCamera(grid, DESKTOP));
    expect(heads.map((h) => h.column.label)).toContain('Pods');
    const phone = gridLayout(small, { picked: [], viewport: PHONE });
    expect(columnHeads(phone, PHONE, fitCamera(phone, PHONE))).toEqual([]);
  });

  /* The stage beside the drawer at 1440, and alone at 1100. A line under the heads takes height from the grid,
     which shrinks the columns; their titles stay whole, and the grid still fits its width. */
  it.each([
    ['beside the drawer at 1440', { width: 950, height: 740 }],
    ['alone at 1100', { width: 1100, height: 780 }],
    ['alone at 800', { width: 800, height: 600 }],
  ])('keeps every column title whole with lines under the heads, %s', (_, viewport) => {
    const layout = gridLayout(crowded(small), { picked: [], viewport, notes: ['run', 'net', 'cfg', 'sto', 'acc', 'pol'] });
    const camera = fitCamera(layout, viewport);
    expect(layout.columns.some((c) => (c.w + GAP) % (TILE_W + GAP) > 0.01), 'a column is wider than its tiles').toBe(true);
    expect(columnHeads(layout, viewport, camera).filter((h) => h.cut).map((h) => h.column.label)).toEqual([]);
    expect(layout.box.w * camera.k).toBeLessThanOrEqual(viewport.width - layout.inset.l - layout.inset.r + 0.5);
    layout.columns.slice(1).forEach((column, i) => expect(column.x).toBeGreaterThan(layout.columns[i]!.x + layout.columns[i]!.w));
  });

  /* Below the width all the titles need, widening the columns would push the last ones off the stage, or shrink
     the tiles to nothing. The grid then stays as it fits. */
  it.each([720, 740, 760, 780])('a grid too narrow for every title still fits its width, at %d', (width) => {
    const viewport = { width, height: 900 };
    const layout = gridLayout(crowded(small), { picked: [], viewport, notes: ['run', 'net', 'cfg', 'sto', 'acc', 'pol'] });
    expect(columnHeads(layout, viewport, fitCamera(layout, viewport)).some((h) => h.cut)).toBe(true);
    expect(layout.scale).toBeGreaterThan(0.2);
    expect(layout.box.w * layout.scale).toBeLessThanOrEqual(width - layout.inset.l - layout.inset.r + 0.5);
  });

  it('a change in the cluster does not move the grid', () => {
    const before = pan(deep, DESKTOP, fitCamera(deep, DESKTOP), 0, -3000);
    const anchor = anchorOf(deep, DESKTOP, before, false)!;
    const changed = { ...big, objects: new Map([...big.objects].filter(([, o]) => o.namespace !== 'team-001')) };
    const again = gridLayout(changed, { picked: [], viewport: DESKTOP });
    const after = keepAnchor(again, DESKTOP, anchor)!;
    const was = onScreen(deep.rects.get(anchor.key)!, before);
    const is = onScreen(again.rects.get(anchor.key)!, after);
    expect(Math.abs(is.y - was.y)).toBeLessThan(2);
  });

  it('a grid nobody has scrolled stays at its top when the cluster changes', () => {
    expect(anchorOf(deep, DESKTOP, fitCamera(deep, DESKTOP), false)).toBeNull();
  });

  it('a resize keeps the middle card of a long grid where it was, scrolled or not', () => {
    expect(anchorOf(deep, DESKTOP, fitCamera(deep, DESKTOP), true)).not.toBeNull();
    expect(anchorOf(grid, DESKTOP, fitCamera(grid, DESKTOP), true), 'all of it is in view').toBeNull();
  });

  it('a zoomed grid keeps its place when the cluster changes, and one that shows everything is left to fit', () => {
    const near = zoomAt(grid, DESKTOP, fitCamera(grid, DESKTOP), 2.5);
    expect(anchorOf(grid, DESKTOP, near, false)).not.toBeNull();
    expect(anchorOf(grid, DESKTOP, fitCamera(grid, DESKTOP), false)).toBeNull();
    // A card that reads differently is not a card that moved; one card fewer is.
    expect(sameGeometry(grid, gridLayout(small, { picked: [], viewport: DESKTOP }))).toBe(true);
    const fewer = { ...small, objects: new Map([...small.objects].slice(1)) };
    expect(sameGeometry(grid, gridLayout(fewer, { picked: [], viewport: DESKTOP }))).toBe(false);
    expect(sameGeometry(grid, gridLayout(small, { picked: [], viewport: PHONE }))).toBe(false);
  });

  it('a dependency graph has no scrollbar; it scrolls and pinches like the grid', () => {
    const picked = objectKey({ group: 'apps', kind: 'Deployment', namespace: 'bank', name: 'api' });
    const graph = graphLayout(small, { picked, viewport: DESKTOP })!;
    const c = openingCamera(graph, DESKTOP);
    expect(scrollbarOf(graph, DESKTOP, c)).toBeNull();
    expect(pageCamera(graph, DESKTOP, c, 'End')).toBeNull();
    const near = zoomAt(graph, DESKTOP, c, 2);
    expect(near.k).toBeGreaterThan(c.k);
    expect(pan(graph, DESKTOP, near, -40, 0).x).toBeLessThan(near.x);
    expect(visibleTiles(graph, DESKTOP, c)).toHaveLength(graph.rects.size);
  });

  it('arrow keys move between cards, one way each, and the view follows', () => {
    const c = fitCamera(grid, DESKTOP);
    const first = neighbourTile(grid, DESKTOP, c, null, 'ArrowRight')!;
    expect(grid.rects.has(first)).toBe(true);
    const at = (key: ObjectKey | string) => grid.rects.get(key as ObjectKey)!;
    const right = neighbourTile(grid, DESKTOP, c, first, 'ArrowRight')!;
    expect(at(right).x).toBeGreaterThan(at(first).x);
    const down = neighbourTile(grid, DESKTOP, c, first, 'ArrowDown')!;
    expect(at(down).y).toBeGreaterThan(at(first).y);
    expect(neighbourTile(grid, DESKTOP, c, first, 'ArrowUp')).toBeNull();
    expect(neighbourTile(grid, DESKTOP, c, first, 'Enter')).toBeNull();
    const last = deep.rows.at(-1)!.tiles[0]!;
    const followed = followTile(deep, DESKTOP, fitCamera(deep, DESKTOP), last);
    const s = onScreen(deep.rects.get(last)!, followed);
    expect(s.y + s.h).toBeLessThanOrEqual(DESKTOP.height);
  });
});

describe('what the grid, a graph, a card and the find box show', () => {
  let snap: ClusterSnapshot;
  let m: ClusterModel;
  let ctx: CardContext;
  beforeAll(async () => {
    const { store } = fakeCluster();
    const { stop } = await firstRead(store);
    stop();
    store.setProposed([{ group: '', kind: 'ConfigMap', namespace: 'bank', name: 'retry-policy', change: 'prop-1' }]);
    snap = store.resource.get().value!;
    m = snap.model;
    ctx = { now: 0, usage: snap.usage, pods: snap.pods };
  });

  const key = (kind: string, namespace: string, name: string, group = '') => objectKey({ group, kind, namespace, name });
  const object = (of: ObjectKey) => m.objects.get(of)!;

  it('shows a reference to something that does not exist as missing, in a graph and not in the grid', () => {
    const graph = graphLayout(m, { picked: key('Deployment', 'data', 'backup', 'apps'), viewport: DESKTOP })!;
    const gone = object(key('StorageClass', '', 'fast', 'storage.k8s.io'));
    expect(gone.detail.level).toBe('missing');
    expect(graph.rects.has(gone.key)).toBe(true);
    expect(graph.shown).toBe([...graph.rects.keys()].filter((k) => object(k as ObjectKey).detail.level !== 'missing').length);
    expect(graph.links.filter((l) => l.b === gone.key).map((l) => l.kind)).toEqual(['lost']);
    expect(cardOf(m, gone, ctx).status.text).toBe('Not in the cluster');
    expect(cardOf(m, gone, ctx).facts).toEqual([{ label: 'Asked for by', value: 'backup-data' }]);
    expect(gridLayout(m, { picked: [], viewport: DESKTOP }).rects.has(gone.key)).toBe(false);
  });

  it('gives a Secret its name and who refers to it, nothing more', () => {
    const secret = object(key('Secret', 'bank', 'api-db'));
    expect(secret.detail).toEqual({ level: 'named' });
    expect(cardOf(m, secret, ctx)).toEqual({
      status: { tone: 'ok', text: 'Known by name only' },
      bars: [],
      facts: [
        { label: 'Referred to by', value: 'deploy api, ing api' },
        { label: 'Type and keys', value: 'Not read' },
        { label: 'Values', value: 'Never read' },
      ],
    });
  });

  it('keeps the picked namespace and the cluster-wide objects it uses under the namespace filter', () => {
    const grid = gridLayout(m, { picked: ['bank'], viewport: DESKTOP });
    expect(grid.rows.map((r) => r.namespace)).toEqual(['', 'bank']);
    expect(grid.rects.has(key('Deployment', 'shop', 'web', 'apps'))).toBe(false);
    const wide = scope(m, ['bank']).filter((o) => !o.namespace);
    expect(wide.map((o) => o.name).sort()).toEqual(['node-a', 'pv-ledger', 'standard']);
  });

  it('lists find matches with names that start with the typed text first', () => {
    const held = { namespaces: snap.namespaces, model: m };
    const found = matchNames(held, 'b', new Map());
    /* "lab" holds a "b" but does not start with it. As a namespace it would otherwise come before every object. */
    expect(found.slice(0, 6).map((f) => f.label)).toEqual(['bank', 'data/backup', 'data/backup-1', 'data/backup-1-0', 'data/backup-data', 'lab']);
    expect(found[0]).toMatchObject({ id: 'bank', kind: 'Namespace' });
    expect(found).toHaveLength(8);
    expect(matchNames(held, 'zzz', new Map())).toEqual([]);
  });

  it('never judges health: a card’s only tones are changing, proposed and ok', () => {
    const tones = new Set([...m.objects.values()].map((o) => cardOf(m, o, ctx).status.tone));
    expect([...tones].sort()).toEqual(['chg', 'new', 'ok']);
    expect(cardOf(m, object(key('Deployment', 'ops', 'worker', 'apps')), ctx).status).toEqual({ tone: 'chg', text: 'Change in progress' });
    expect(cardOf(m, object(key('Pod', 'bank', 'api-1-2')), ctx).status).toEqual({ tone: 'ok', text: 'Out of memory' });
  });

  it('adds up a clicked stack’s pods, lists 40 of them, the least common status first, and narrows', () => {
    const pile = [...gridLayout(m, { picked: [], viewport: DESKTOP }).tiles.values()].filter(isStack)[0]!;
    const card = stackCard(m, pile, ctx, new Map());
    expect(card.status.text).toBe('42 of 45 ready');
    expect(card.facts).toContainEqual({ label: 'Owned by', value: 'ReplicaSet web-1' });
    expect(card.facts).toContainEqual({ label: 'Spread over', value: '2 nodes' });
    const all = stackRows(card, '');
    expect([all.rows.length, all.note]).toEqual([40, 'and 5 more. Type part of a name or a status to narrow it down.']);
    expect(all.rows.slice(0, 4).map((r) => r.status)).toEqual(['Starting', 'Starting', 'Starting', 'Ready']);
    const starting = stackRows(card, 'start');
    expect([starting.rows.length, starting.note]).toEqual([3, '']);
    expect(stackRows(card, 'nothing like this').note).toBe('Nothing matches.');
  });

  const gridOf = () => gridLayout(m, { picked: [], viewport: DESKTOP });
  const stacksIn = (layout: Pick<GridLayout, 'tiles'>) => [...layout.tiles.values()].filter(isStack);

  it('links a workload to what it uses, by verb, and to what it owns', () => {
    const api = key('Deployment', 'bank', 'api', 'apps');
    expect(usesOf(m, api).map((u) => `${u.verb} ${object(u.key).name}`).sort()).toEqual(['mounts ledger', 'reads api-config', 'reads api-db', 'runs as api']);
    expect(familyOf(m, api).map((k) => object(k).name).sort()).toEqual(['api-1', 'api-1-0', 'api-1-1', 'api-1-2']);
  });

  it('leaves out a ReplicaSet scaled to 0 that has no pods', () => {
    expect(m.objects.has(key('ReplicaSet', 'bank', 'api-1', 'apps'))).toBe(true);
    expect(m.objects.has(key('ReplicaSet', 'bank', 'api-0', 'apps'))).toBe(false);
  });

  it('draws in a Deployment’s graph only what is tied to it', () => {
    const graph = graphLayout(m, { picked: key('Deployment', 'bank', 'api', 'apps'), viewport: DESKTOP })!;
    expect(graph.rects.has(key('ConfigMap', 'bank', 'api-config'))).toBe(true);
    expect(graph.rects.has(key('ConfigMap', 'bank', 'retry-policy'))).toBe(false);
    expect(graph.rects.has(key('Deployment', 'shop', 'web', 'apps'))).toBe(false);
  });

  it('draws one stack for alike pods, and row and column still count every one of them', () => {
    const grid = gridOf();
    expect(stacksIn(grid).map((s) => [s.name, s.members.length])).toEqual([['web-1', 45]]);
    /* The Deployment, its ReplicaSet, the ServiceAccount and the 45 pods. */
    expect(grid.rows.find((r) => r.namespace === 'shop')!.count).toBe(48);
    expect(grid.columns.find((c) => c.id === 'pod')!.count).toBe(49);
  });

  it('draws a big Deployment’s graph as a few cards, and says how many objects they stand for', () => {
    const graph = graphLayout(m, { picked: key('Deployment', 'shop', 'web', 'apps'), viewport: DESKTOP })!;
    expect(graph.rects.size).toBeLessThan(10);
    /* The Deployment, its ReplicaSet, 45 pods, their 2 nodes and the ServiceAccount they run as. */
    expect(focusLine(graph).count).toBe(`50 of ${scope(m, []).length} objects`);
  });

  it('folds the pods in the graph on a phone too', () => {
    const graph = graphLayout(m, { picked: key('Deployment', 'shop', 'web', 'apps'), viewport: PHONE })!;
    expect(graph.tall).toBe(true);
    expect(stacksIn(graph).map((s) => [s.name, s.members.length])).toEqual([['web-1', 45]]);
  });

  it('calls a stack folded by kind alone by its namespace, not by an owner', () => {
    const tight = graphLayout(m, { picked: key('Node', '', 'node-a'), viewport: DESKTOP, limits: { ...FOLD, kind: 2 } })!;
    const mixed = stacksIn(tight).find((s) => s.mixed)!;
    const opened = graphLayout(m, { picked: mixed, viewport: DESKTOP })!;
    expect(focusLine(opened)).toMatchObject({ lead: '3 Pods', middle: '', name: 'in bank' });
  });

  it('counts beside a namespace the Feed items in its row, each once', () => {
    const grid = gridOf();
    const fed = new Map([
      [stacksIn(grid)[0]!.members[0]!.key, [{ item: 'a' }]],
      [key('Deployment', 'shop', 'web', 'apps'), [{ item: 'a' }, { item: 'b' }]],
    ]);
    const of = (namespace: string) => rowFed(grid, grid.rows.find((r) => r.namespace === namespace)!, fed);
    expect([of('shop'), of('bank')]).toEqual([2, 0]);
  });

  it('marks a stack with the Feed items that name anything inside it', () => {
    const pile = stacksIn(gridOf())[0]!;
    const fed = new Map([
      [pile.members[3]!.key, [{ item: 'a' }]],
      [pile.members[40]!.key, [{ item: 'a' }, { item: 'b' }]],
    ]);
    expect(fedOf(pile, fed)).toEqual([{ item: 'a' }, { item: 'b' }]);
  });
});
