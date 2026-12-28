/* The reads of the Cluster page, held as plain subscribable state (a Resource) that the engine reads without React.
   In order: namespaces and API discovery; one metadata-only list for each kind, pods and ReplicaSets as the
   server's Table, so every object can be placed; then whole objects in the background; one pod in full only when
   its card is opened. Polls are silent, keep what was read, stop while the tab is hidden, and read a whole kind
   again only when a resourceVersion in it changed. A list that was refused is not asked again until its Retry or a
   reload. No watches. */
import { PermissionError, type ApiError } from '../api/errors';
import type { ClusterApi, ListForm } from '../api/cluster';
import type { ResourcesApi, ResourceType } from '../api/resources';
import { arr, num, obj, str } from '../api/decode';
import { objectKey, type ObjectKey } from '../routes';
import { Resource, toApiError } from '../state/resource';
import { kindsOf, METRICS_GROUP } from './kinds';
import { buildModel, type ClusterModel, type KindRead, type KindState, type ProposedObject, type UsageByPod } from './model';
import { listVersion, parseFullPage, parseMetaPage, parsePodFacts, parsePodMetrics, parseTablePage } from './parse';
import type { KindId, KindInfo, PodFacts, ReadObject, Usage } from './types';

export interface ObjectEvent {
  type: string;
  reason: string;
  message: string;
  count: number;
  /** Epoch milliseconds. */
  at: number | null;
}

export interface KindProgress {
  info: KindInfo;
  state: KindState;
  /** Objects read so far. */
  count: number;
  /** Namespaces where the person may not list the kind. */
  forbiddenIn: readonly string[];
}

export interface ClusterSnapshot {
  /** 'skeleton': nothing to lay out yet. 'filling': every object is placed and whole objects are arriving. */
  phase: 'skeleton' | 'filling' | 'ready';
  model: ClusterModel;
  usage: UsageByPod;
  /** Pods whose card has been opened, read in full. */
  pods: ReadonlyMap<ObjectKey, PodFacts>;
  /** The events of objects whose card has been opened, at most 3 each. */
  events: ReadonlyMap<ObjectKey, readonly ObjectEvent[]>;
  kinds: readonly KindProgress[];
  /** What the first read is on: "Reading pods, 1,500 so far". */
  reading: { plural: string; count: number } | null;
  /** The namespaces the person can list. */
  namespaces: readonly string[];
  /** API groups discovery could not read: their kinds are not on the page. */
  unreadGroups: readonly string[];
  /**
   * Set while a kind already on the page could not be read again: when everything on the page was last read
   * without a failure, in epoch milliseconds.
   */
  staleAt: number | null;
}

export interface ClusterStore {
  /** Subscribing starts the reads; the last unsubscribe stops them and keeps what was read. */
  resource: Resource<ClusterSnapshot>;
  /** The namespaces picked. Matters where lists go namespace by namespace. */
  setPicked: (namespaces: readonly string[]) => void;
  /** Objects open changes would create. */
  setProposed: (proposed: readonly ProposedObject[]) => void;
  /** Call when a card is drawn at full size: reads that object's events, and a pod in full. */
  openCard: (key: ObjectKey) => Promise<void>;
  /** Reads kinds again after they failed. */
  retry: (...kinds: KindId[]) => Promise<void>;
  /** Reads once, if nothing has been read: for the find box on another page. */
  prime: () => void;
}

export interface ClusterDeps {
  cluster: ClusterApi;
  resources: Pick<ResourcesApi, 'types' | 'get' | 'events'>;
  /** The namespaces the person can list; rejects when they may not list namespaces. */
  namespaces: (signal: AbortSignal) => Promise<readonly string[]>;
  pollMs: () => number;
}

/** Kinds read at once, and namespaces at once for a kind listed namespace by namespace. */
const PARALLEL = 4;
/** While the first read fills in, the page is told at most this often. */
const PARTIAL_MS = 250;

interface Hold {
  read: KindRead;
  /** The resourceVersions of what is held, to tell whether anything changed. */
  signature: string;
  /** Whether whole objects (or table rows) are held. */
  complete: boolean;
}

const signatureOf = (objects: readonly ReadObject[]): string =>
  objects.map((o) => `${o.detail.meta.uid}:${o.detail.meta.resourceVersion}`).sort().join(' ');

async function pool<T>(items: readonly T[], size: number, run: (item: T) => Promise<void>): Promise<void> {
  let next = 0;
  await Promise.all(
    Array.from({ length: Math.min(size, items.length) }, async () => {
      while (next < items.length) await run(items[next++]!);
    }),
  );
}

const PARSE: Record<ListForm, (body: unknown, info: KindInfo) => ReadObject[]> = {
  meta: parseMetaPage,
  table: parseTablePage,
  full: parseFullPage,
};

const EMPTY_USAGE: UsageByPod = new Map();

export function createClusterStore(deps: ClusterDeps): ClusterStore {
  let types: ResourceType[] | null = null;
  let kinds: KindInfo[] = [];
  let unreadGroups: string[] = [];
  let namespaces: readonly string[] = [];
  let namespacesListed = false;
  let picked: readonly string[] = [];
  let proposed: readonly ProposedObject[] = [];
  const holds = new Map<KindId, Hold>();
  /* What the person was refused, by kind: a kind is in here once its list across the cluster was refused, and
     from then on it is listed namespace by namespace, leaving out the namespaces in its set. */
  const refusals = new Map<KindId, Map<string, PermissionError>>();
  let usage: UsageByPod = EMPTY_USAGE;
  let pods: ReadonlyMap<ObjectKey, PodFacts> = new Map();
  let events: ReadonlyMap<ObjectKey, readonly ObjectEvent[]> = new Map();
  const opened = new Map<ObjectKey, { version: string; at: number }>();
  let reading: ClusterSnapshot['reading'] = null;
  let model: ClusterModel | null = null;
  let stale = true;
  let goodAt: number | null = null;

  const namespacesFor = (): string[] => {
    if (!namespacesListed) return [...picked];
    return picked.length ? namespaces.filter((n) => picked.includes(n)) : [...namespaces];
  };

  const snapshot = (phase: ClusterSnapshot['phase']): ClusterSnapshot => {
    if (stale || !model) {
      model = buildModel({ kinds, served: types ?? [], reads: new Map([...holds].map(([id, h]) => [id, h.read])), namespaces, proposed });
      stale = false;
    }
    return {
      phase,
      model,
      usage,
      pods,
      events,
      kinds: kinds
        .filter((k) => k.read !== 'named')
        .map((info) => {
          const read = holds.get(info.id)?.read;
          return { info, state: read?.state ?? { state: 'reading' as const }, count: read?.objects.length ?? 0, forbiddenIn: read?.forbiddenIn ?? [] };
        }),
      reading,
      namespaces,
      unreadGroups,
      staleAt: [...holds.values()].some((h) => h.read.state.state === 'failed' && h.read.objects.length) ? goodAt : null,
    };
  };

  /** Puts what is held on screen now, outside a read. */
  const publish = () => {
    const now = resource.get().value;
    if (now) resource.set(snapshot(now.phase));
  };

  interface Listed {
    objects: ReadObject[];
    covered: ReadonlySet<string> | null;
    forbiddenIn: string[];
    /** Set when not one list was allowed. */
    refused: PermissionError | null;
  }

  async function listKind(info: KindInfo, form: ListForm, signal: AbortSignal, onPage: (count: number) => void): Promise<Listed> {
    const out: ReadObject[] = [];
    const one = (namespace: string) =>
      deps.cluster.list(
        { group: info.group, version: info.version, resource: info.resource, namespace },
        form,
        (body) => {
          /* A list with no resourceVersion is not a list: an HTML error page, say. */
          if (!listVersion(body) && !arr(obj(body).items).length && !arr(obj(body).rows).length && !obj(body).kind) {
            throw new Error('not a list');
          }
          for (const o of PARSE[form](body, info)) out.push(o);
          onPage(out.length);
        },
        signal,
      );
    let refused = refusals.get(info.id);
    if (!refused) {
      try {
        await one('');
        return { objects: out, covered: null, forbiddenIn: [], refused: null };
      } catch (e) {
        if (!(e instanceof PermissionError)) throw e;
        refused = new Map(info.namespaced ? [] : [['', e]]);
        refusals.set(info.id, refused);
        out.length = 0;
      }
    }
    if (!info.namespaced) return { objects: [], covered: null, forbiddenIn: [], refused: refused.get('')! };
    const known = refused;
    const targets = namespacesFor();
    await pool(
      targets.filter((n) => !known.has(n)),
      PARALLEL,
      async (namespace) => {
        try {
          await one(namespace);
        } catch (e) {
          if (!(e instanceof PermissionError)) throw e;
          known.set(namespace, e);
        }
      },
    );
    const forbiddenIn = targets.filter((n) => known.has(n)).sort();
    /* Refused everywhere it was tried: the kind's own state. It names a namespace only when there was one. */
    const all = !targets.length
      ? new PermissionError('you may not list this kind', 'list', info.resource, '')
      : forbiddenIn.length === targets.length
        ? new PermissionError('you may not list this kind', 'list', info.resource, targets.length === 1 ? targets[0]! : '')
        : null;
    return { objects: out, covered: new Set(targets), forbiddenIn, refused: all };
  }

  /** Reads one kind in one form and holds it. A failure is that kind's state; what was held stays. */
  async function readKind(info: KindInfo, form: ListForm, complete: boolean, signal: AbortSignal, onPage: (count: number) => void): Promise<void> {
    const before = holds.get(info.id);
    let next: Hold;
    try {
      const listed = await listKind(info, form, signal, onPage);
      if (listed.refused) {
        const { verb, namespace } = listed.refused;
        next = {
          read: { state: { state: 'forbidden', verb, resource: info.resource, namespace }, objects: [], covered: listed.covered, forbiddenIn: listed.forbiddenIn },
          signature: '',
          complete: true,
        };
      } else {
        next = {
          read: { state: { state: 'ready' }, objects: listed.objects, covered: listed.covered, forbiddenIn: listed.forbiddenIn },
          signature: signatureOf(listed.objects),
          complete,
        };
      }
    } catch (e) {
      if (signal.aborted) return;
      const error: ApiError = toApiError(e);
      next = {
        read: {
          state: { state: 'failed', status: error.status, message: error.message },
          objects: before?.read.objects ?? [],
          covered: before?.read.covered ?? null,
          forbiddenIn: before?.read.forbiddenIn ?? [],
        },
        signature: before?.signature ?? '',
        complete: before?.complete ?? false,
      };
    }
    if (signal.aborted) return;
    if (before && same(before, next)) return;
    holds.set(info.id, next);
    stale = true;
  }

  /** Nothing about the kind changed, so its objects, and the model, stay as they are. */
  const same = (a: Hold, b: Hold) =>
    a.complete === b.complete &&
    a.signature === b.signature &&
    JSON.stringify([a.read.state, a.read.forbiddenIn, [...(a.read.covered ?? [])]]) === JSON.stringify([b.read.state, b.read.forbiddenIn, [...(b.read.covered ?? [])]]);

  /** A whole-object kind on a poll: its metadata first, and the whole list only if a resourceVersion moved. */
  async function refreshFull(info: KindInfo, signal: AbortSignal): Promise<void> {
    const before = holds.get(info.id);
    if (before?.complete && before.read.state.state === 'ready') {
      try {
        const listed = await listKind(info, 'meta', signal, () => undefined);
        if (!listed.refused && signatureOf(listed.objects) === before.signature) return;
      } catch {
        /* The whole read below says what went wrong. */
      }
    }
    await readKind(info, 'full', true, signal, () => undefined);
  }

  async function readUsage(signal: AbortSignal): Promise<void> {
    if (!types?.some((t) => t.group === METRICS_GROUP && t.resource === 'pods')) return;
    const next = new Map<ObjectKey, Usage>();
    const take = (items: unknown[]) => {
      for (const v of items) {
        const m = parsePodMetrics(v);
        if (m) next.set(objectKey({ group: '', kind: 'Pod', namespace: m.namespace, name: m.name }), m.usage);
      }
    };
    /* Usage is extra: where it cannot be read it is left out, with no error. */
    try {
      take(await deps.cluster.podMetrics('', signal));
    } catch (e) {
      if (e instanceof PermissionError) {
        await pool(namespacesFor(), PARALLEL, async (ns) => {
          await deps.cluster.podMetrics(ns, signal).then(take, () => undefined);
        });
      }
    }
    if (signal.aborted) return;
    /* The same numbers keep the same map, so a poll that changed nothing draws nothing. */
    if (JSON.stringify([...next]) !== JSON.stringify([...usage])) usage = next;
  }

  async function read(signal: AbortSignal): Promise<ClusterSnapshot> {
    const first = resource.get().value?.phase !== 'ready';
    const [listed] = await Promise.all([
      deps.namespaces(signal).then(
        (list) => ({ list, ok: true }),
        /* Refused: only the picked namespaces can be tried. Any other failure keeps the last list: the lists of
           the other kinds do not depend on it. */
        (e: unknown) => (e instanceof PermissionError ? { list: [] as readonly string[], ok: false } : { list: namespaces, ok: namespacesListed }),
      ),
      (async () => {
        if (types && !unreadGroups.length) return;
        const failed: string[] = [];
        types = await deps.resources.types(signal, (g) => failed.push(g));
        unreadGroups = failed.sort();
        kinds = kindsOf(types);
        stale = true;
      })(),
    ]);
    signal.throwIfAborted();
    if (listed.list.join() !== namespaces.join() || listed.ok !== namespacesListed) stale = true;
    namespaces = listed.list;
    namespacesListed = listed.ok;

    const readable = kinds.filter((k) => k.read !== 'named');
    const placing = readable.filter((k) => k.read !== 'support');
    const whole = readable.filter((k) => k.read === 'full' || k.read === 'support');

    let timer: ReturnType<typeof setTimeout> | undefined;
    const partial = (phase: ClusterSnapshot['phase']) => {
      if (!first || timer !== undefined) return;
      timer = setTimeout(() => {
        timer = undefined;
        if (!signal.aborted) resource.set(snapshot(phase));
      }, PARTIAL_MS);
    };
    /* The rows of the first read's placeholders are known before the first list is in. */
    if (first && !resource.get().value) resource.set(snapshot('skeleton'));
    try {
      /* The skeleton: enough of every object to place it. A kind already held complete is left alone here. */
      await pool(placing, PARALLEL, async (info) => {
        const held = holds.get(info.id);
        const onPage = (count: number) => {
          if (!first) return;
          reading = { plural: info.resource, count };
          partial('skeleton');
        };
        if (info.read !== 'full') await readKind(info, info.read === 'table' ? 'table' : 'meta', true, signal, onPage);
        else if (!held?.complete) await readKind(info, 'meta', false, signal, onPage);
      });
      signal.throwIfAborted();
      clearTimeout(timer);
      timer = undefined;
      reading = null;
      if (first) resource.set(snapshot('filling'));
      await Promise.all([
        readUsage(signal),
        pool(whole, PARALLEL, async (info) => {
          if (first && !holds.get(info.id)?.complete) await readKind(info, 'full', true, signal, () => partial('filling'));
          else await refreshFull(info, signal);
          partial('filling');
        }),
      ]);
    } finally {
      clearTimeout(timer);
    }
    signal.throwIfAborted();
    reading = null;
    if (![...holds.values()].some((h) => h.read.state.state === 'failed')) goodAt = Date.now();
    const next = snapshot('ready');
    const now = resource.get().value;
    /* Nothing changed: the same value, so nothing on screen is drawn again. */
    return now && now.phase === 'ready' && now.model === next.model && now.usage === next.usage ? now : next;
  }

  const resource = new Resource<ClusterSnapshot>(read, { pollMs: deps.pollMs });

  async function openCard(key: ObjectKey): Promise<void> {
    const o = resource.get().value?.model.objects.get(key);
    if (!o || o.detail.level === 'missing' || o.detail.level === 'named' || o.detail.level === 'proposed') return;
    const version = o.detail.meta.resourceVersion;
    /* Read again when the object changed, and when a poll's time has passed since the last read: an Event about
       an object does not change the object's resourceVersion. */
    const last = opened.get(key);
    if (last && last.version === version && Date.now() - last.at < deps.pollMs()) return;
    opened.set(key, { version, at: Date.now() });
    const info = kinds.find((k) => k.id === o.kindId);
    if (!info) return;
    const address = { group: info.group, version: info.version, resource: info.resource, namespace: o.namespace, name: o.name };
    const isPod = o.group === '' && o.kind === 'Pod';
    await Promise.all([
      isPod
        ? deps.resources.get(address).then(
            (raw) => void (pods = new Map(pods).set(key, parsePodFacts(raw))),
            () => void opened.delete(key),
          )
        : undefined,
      deps.resources.events(address, o.kind).then(
        (list) => {
          const found = arr(obj(list).items).map((v): ObjectEvent => {
            const e = obj(v);
            const at = Date.parse(str(e.lastTimestamp) || str(e.eventTime) || str(e.firstTimestamp));
            return { type: str(e.type), reason: str(e.reason), message: str(e.message), count: num(e.count) || 1, at: Number.isNaN(at) ? null : at };
          });
          events = new Map(events).set(key, found.sort((a, b) => (b.at ?? 0) - (a.at ?? 0)).slice(0, 3));
        },
        /* Events are extra: a card without them is complete. */
        () => undefined,
      ),
    ]);
    publish();
  }

  let primed = false;
  return {
    resource,
    openCard,
    setPicked(next) {
      if (next.join() === picked.join()) return;
      picked = [...next];
      /* Only lists that go namespace by namespace depend on the pick. */
      if (!refusals.size || !resource.get().value) return;
      void resource.refresh();
    },
    setProposed(next) {
      if (JSON.stringify(next) === JSON.stringify(proposed)) return;
      proposed = next;
      stale = true;
      publish();
    },
    async retry(...failed) {
      for (const kind of failed) {
        holds.delete(kind);
        refusals.delete(kind);
      }
      stale = true;
      await resource.refresh();
    },
    prime() {
      if (primed || resource.get().value) return;
      primed = true;
      /* Subscribing until the first whole answer, then letting go so it does not poll. */
      const off = resource.subscribe(() => {
        const s = resource.get();
        if (s.value?.phase !== 'ready' && !s.error) return;
        primed = false;
        off();
      });
    },
  };
}
