/* The reads put together: one object per card, and the links between them. Pure. */
import { objectKey, type ObjectKey } from '../routes';
import { selects } from './selectors';
import {
  kindId,
  type ClusterObject,
  type Detail,
  type KindId,
  type KindInfo,
  type NamedRef,
  type OwnerRef,
  type ReadObject,
  type Spec,
  type Usage,
} from './types';

/* ---------- What the reads hand over ---------- */

/** How the read of one kind stands. A kind that may not be listed, or failed, is a state of that kind alone. */
export type KindState =
  | { state: 'reading' }
  | { state: 'ready' }
  | { state: 'forbidden'; verb: string; resource: string; namespace: string }
  | { state: 'failed'; status: number; message: string };

export interface KindRead {
  state: KindState;
  /** The last objects read. Kept while a later read is refused or fails. */
  objects: readonly ReadObject[];
  /** The namespaces the objects cover. Null: the whole cluster. */
  covered: ReadonlySet<string> | null;
  /** Namespaces left out because the person may not list the kind there. */
  forbiddenIn: readonly string[];
}

/** An object an open change would create, so it is not in the cluster yet. */
export interface ProposedObject {
  group: string;
  kind: string;
  namespace: string;
  name: string;
  /** The SREProposal's name. */
  change: string;
}

/** A type as API discovery names it, drawn or not. */
export interface ServedType {
  group: string;
  resource: string;
  kind: string;
  namespaced: boolean;
}

export interface ModelInput {
  kinds: readonly KindInfo[];
  /** Every type discovery serves: what a CustomResourceDefinition's card says comes from here. */
  served?: readonly ServedType[];
  reads: ReadonlyMap<KindId, KindRead>;
  /** The namespaces the person can list; rows exist for these even when empty of objects. */
  namespaces: readonly string[];
  proposed?: readonly ProposedObject[];
}

/* ---------- The model ---------- */

/** What one object uses another for. The words of the dashed lines. */
export type Verb =
  | 'bound to' | 'made by' | 'runs on' | 'selects' | 'runs as' | 'scales' | 'protects' | 'mounts' | 'asks for' | 'reads'
  | 'routes to' | 'TLS from' | 'handled by' | 'issued by' | 'signed by' | 'applies to' | 'grants' | 'given to';

export interface Use {
  /** The object at the other end: what is used in `uses`, who uses it in `usedBy`. */
  key: ObjectKey;
  verb: Verb;
}

export interface ClusterModel {
  objects: ReadonlyMap<ObjectKey, ClusterObject>;
  uses: ReadonlyMap<ObjectKey, readonly Use[]>;
  usedBy: ReadonlyMap<ObjectKey, readonly Use[]>;
  /** The objects each object owns. */
  children: ReadonlyMap<ObjectKey, readonly ObjectKey[]>;
  kinds: ReadonlyMap<KindId, KindInfo>;
  /** By `{resource}.{group}`, the name of a CustomResourceDefinition. */
  served: ReadonlyMap<string, ServedType>;
  endpoints: ReadonlyMap<ObjectKey, { ready: number; total: number }>;
  /** Kinds that have no list: nothing may be said to be missing from them. */
  reads: ReadonlyMap<KindId, KindRead>;
}

const NONE: readonly never[] = [];
export const usesOf = (m: ClusterModel, key: ObjectKey): readonly Use[] => m.uses.get(key) ?? NONE;
export const usersOf = (m: ClusterModel, key: ObjectKey): readonly Use[] => m.usedBy.get(key) ?? NONE;
export const childrenOf = (m: ClusterModel, key: ObjectKey): readonly ObjectKey[] => m.children.get(key) ?? NONE;

type SpecFor<S, K> = S extends Spec ? (Extract<S['of'], K> extends never ? never : S) : never;

/** The whole object's spec, when it has been read. */
export const specOf = <K extends Spec['of']>(o: ClusterObject, ...of: K[]): SpecFor<Spec, K> | null =>
  o.detail.level === 'full' && (of as string[]).includes(o.detail.spec.of) ? (o.detail.spec as SpecFor<Spec, K>) : null;

export const metaOf = (o: ClusterObject) => ('meta' in o.detail ? o.detail.meta : null);
export const podRow = (o: ClusterObject) => (o.detail.level === 'row' && o.detail.row.of === 'pod' ? o.detail.row : null);
export const replicaSetRow = (o: ClusterObject) => (o.detail.level === 'row' && o.detail.row.of === 'replicaset' ? o.detail.row : null);

const RBAC = 'rbac.authorization.k8s.io';
const NETWORKING = 'networking.k8s.io';
const STORAGE = 'storage.k8s.io';
const CERTS = 'cert-manager.io';

const SECRET = kindId('', 'Secret');
const POD = kindId('', 'Pod');

export function buildModel(input: ModelInput): ClusterModel {
  const kinds = new Map(input.kinds.map((k) => [k.id, k]));
  const objects = new Map<ObjectKey, ClusterObject>();
  const uses = new Map<ObjectKey, Use[]>();
  const usedBy = new Map<ObjectKey, Use[]>();
  const children = new Map<ObjectKey, ObjectKey[]>();
  const endpoints = new Map<ObjectKey, { ready: number; total: number }>();

  const keyOf = (info: KindInfo, namespace: string, name: string) =>
    objectKey({ group: info.group, kind: info.kind, namespace: info.namespaced ? namespace : '', name });

  const add = (info: KindInfo, namespace: string, name: string, detail: Detail, labels: Readonly<Record<string, string>>): ClusterObject => {
    const key = keyOf(info, namespace, name);
    const made = objects.get(key);
    if (made) return made;
    const o: ClusterObject = {
      key,
      kindId: info.id,
      group: info.group,
      kind: info.kind,
      namespace: info.namespaced ? namespace : '',
      name,
      short: info.short,
      column: info.column,
      order: info.order,
      labels,
      owner: null,
      detail,
    };
    objects.set(key, o);
    return o;
  };

  for (const [id, read] of input.reads) {
    const info = kinds.get(id);
    if (!info || info.read === 'named') continue;
    for (const { detail } of read.objects) {
      if (info.read === 'support') {
        if (detail.level !== 'full' || detail.spec.of !== 'EndpointSlice' || !detail.spec.service) continue;
        const key = objectKey({ group: '', kind: 'Service', namespace: detail.meta.namespace, name: detail.spec.service });
        const sum = endpoints.get(key) ?? { ready: 0, total: 0 };
        endpoints.set(key, { ready: sum.ready + detail.spec.ready, total: sum.total + detail.spec.total });
        continue;
      }
      add(info, detail.meta.namespace, detail.meta.name, detail, detail.meta.labels);
    }
  }

  /* ---------- Owners ---------- */
  const lookup = (group: string, kind: string, namespace: string, name: string): ClusterObject | undefined => {
    const info = kinds.get(kindId(group, kind));
    return info ? objects.get(keyOf(info, namespace, name)) : undefined;
  };
  for (const o of objects.values()) {
    const ref: OwnerRef | null = metaOf(o)?.owner ?? null;
    if (!ref) continue;
    const owner = lookup(ref.group, ref.kind, o.namespace, ref.name);
    if (!owner || owner === o) continue;
    o.owner = owner.key;
    let list = children.get(owner.key);
    if (!list) children.set(owner.key, (list = []));
    list.push(o.key);
  }
  for (const o of [...objects.values()]) {
    const rs = replicaSetRow(o);
    if (!rs || rs.desired > 0 || children.has(o.key)) continue;
    objects.delete(o.key);
    if (o.owner) children.set(o.owner, (children.get(o.owner) ?? []).filter((k) => k !== o.key));
  }

  /* ---------- Uses ---------- */
  /*
   * The dashed lines, and every "Used by", "Read by", "Mounted by", "Given by", "Protects", "N volumes made from
   * it" and "N workloads run as it". All are worked out here from objects already read; nothing more is fetched.
   */
  const link = (from: ClusterObject, to: ClusterObject | null, verb: Verb) => {
    if (!to || to === from) return;
    let out = uses.get(from.key);
    if (!out) uses.set(from.key, (out = []));
    if (out.some((u) => u.key === to.key)) return;
    out.push({ key: to.key, verb });
    let back = usedBy.get(to.key);
    if (!back) usedBy.set(to.key, (back = []));
    back.push({ key: from.key, verb });
  };

  /**
   * The object a reference names. A Secret is only ever a name. Anything else that is not there is "missing",
   * but only when its kind was listed for that namespace: what was not read is never said to be absent.
   */
  const named = (group: string, kind: string, namespace: string, name: string, optional = false): ClusterObject | null => {
    if (!name) return null;
    const info = kinds.get(kindId(group, kind));
    if (!info) return null;
    const found = objects.get(keyOf(info, namespace, name));
    if (found) return found;
    if (optional) return null;
    if (info.id === SECRET) return add(info, namespace, name, { level: 'named' }, {});
    const read = input.reads.get(info.id);
    if (read?.state.state !== 'ready') return null;
    if (info.namespaced && read.forbiddenIn.includes(namespace)) return null;
    if (info.namespaced && read.covered && !read.covered.has(namespace)) return null;
    return add(info, namespace, name, { level: 'missing' }, {});
  };

  const podsIn = new Map<string, ClusterObject[]>();
  for (const o of objects.values()) {
    if (o.kindId !== POD) continue;
    let list = podsIn.get(o.namespace);
    if (!list) podsIn.set(o.namespace, (list = []));
    list.push(o);
  }
  const pods = (namespace: string) => podsIn.get(namespace) ?? [];

  const refs = (from: ClusterObject, kind: 'ConfigMap' | 'Secret', list: readonly NamedRef[]) => {
    for (const r of list) link(from, named('', kind, from.namespace, r.name, r.optional), 'reads');
  };

  for (const o of [...objects.values()]) {
    const ns = o.namespace;
    const row = podRow(o);
    if (row) {
      link(o, named('', 'Node', '', row.node), 'runs on');
      /* A StatefulSet names each pod's claim {template}-{pod}. */
      const owner = o.owner ? objects.get(o.owner) : undefined;
      for (const t of (owner && specOf(owner, 'StatefulSet'))?.claimTemplates ?? []) {
        link(o, named('', 'PersistentVolumeClaim', ns, `${t}-${o.name}`), 'mounts');
      }
      continue;
    }
    if (o.detail.level !== 'full') continue;
    const spec = o.detail.spec;
    switch (spec.of) {
      case 'Deployment':
      case 'StatefulSet':
      case 'DaemonSet':
      case 'CronJob':
      case 'Job': {
        /* A CronJob's Jobs carry its template: the CronJob says it once. */
        if (spec.of === 'Job' && o.owner) break;
        const t = spec.template;
        refs(o, 'ConfigMap', t.configMaps);
        refs(o, 'Secret', t.secrets);
        for (const claim of t.claims) link(o, named('', 'PersistentVolumeClaim', ns, claim), 'mounts');
        link(o, named('', 'ServiceAccount', ns, t.serviceAccount), 'runs as');
        break;
      }
      case 'Service':
        if (Object.keys(spec.selector).length) {
          for (const p of pods(ns)) if (selects({ matchLabels: spec.selector, matchExpressions: [] }, p.labels)) link(o, p, 'selects');
        }
        break;
      case 'Ingress':
        for (const s of spec.services) link(o, named('', 'Service', ns, s), 'routes to');
        for (const s of spec.tlsSecrets) link(o, named('', 'Secret', ns, s), 'TLS from');
        link(o, named(NETWORKING, 'IngressClass', '', spec.className), 'handled by');
        break;
      case 'PersistentVolumeClaim': {
        const volume = named('', 'PersistentVolume', '', spec.volume);
        link(o, volume, 'bound to');
        if (!spec.volume) link(o, named(STORAGE, 'StorageClass', '', spec.storageClass), 'asks for');
        break;
      }
      case 'PersistentVolume':
        link(o, named(STORAGE, 'StorageClass', '', spec.storageClass), 'made by');
        break;
      case 'HorizontalPodAutoscaler':
        link(o, named(spec.target.group, spec.target.kind, ns, spec.target.name), 'scales');
        break;
      case 'PodDisruptionBudget':
        for (const p of pods(ns)) if (selects(spec.selector, p.labels)) link(o, p, 'protects');
        break;
      case 'NetworkPolicy':
        for (const p of pods(ns)) if (selects(spec.selector, p.labels)) link(o, p, 'applies to');
        break;
      case 'RoleBinding':
      case 'ClusterRoleBinding': {
        link(o, named(RBAC, spec.role.kind, ns, spec.role.name), 'grants');
        for (const s of spec.subjects) if (s.kind === 'ServiceAccount') link(o, named('', 'ServiceAccount', s.namespace, s.name), 'given to');
        break;
      }
      case 'Certificate': {
        const secret = named('', 'Secret', ns, spec.secretName);
        if (secret) link(secret, o, 'issued by');
        if (spec.issuer.group === CERTS) link(o, named(CERTS, spec.issuer.kind, ns, spec.issuer.name), 'signed by');
        break;
      }
      default:
        break;
    }
  }

  for (const p of input.proposed ?? []) {
    const info = kinds.get(kindId(p.group, p.kind));
    if (info && info.read !== 'support') add(info, p.namespace, p.name, { level: 'proposed', change: p.change }, {});
  }

  const served = new Map((input.served ?? []).map((t) => [`${t.resource}.${t.group}`, t]));
  return { objects, uses, usedBy, children, kinds, served, endpoints, reads: input.reads };
}

export type UsageByPod = ReadonlyMap<ObjectKey, Usage>;
