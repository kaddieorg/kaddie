/* The Cluster page's data shapes. Pure types: what one object is, how much is known about it, and what
   a full read of each kind keeps. parse.ts is the only place that makes these from what the cluster sent. */
import type { ObjectKey } from '../routes';

/* ---------- Kinds ---------- */

/** The columns of the page, in their order. A kind belongs to exactly one. */
export type ColumnId = 'run' | 'pod' | 'net' | 'cfg' | 'sto' | 'acc' | 'pol' | 'ext';

/** `group/Kind`, the group empty for the core group. */
export type KindId = string & { readonly __kindId: true };
export const kindId = (group: string, kind: string): KindId => `${group}/${kind}` as KindId;

/**
 * How a kind is read. `meta`: its metadata says all the page shows. `table`: the server's printed columns.
 * `full`: metadata first, then whole objects. `named`: never read (Secrets). `support`: read in full but
 * not drawn.
 */
export type ReadMode = 'meta' | 'table' | 'full' | 'named' | 'support';

/** One kind of the cluster, as API discovery describes it. */
export interface KindInfo {
  id: KindId;
  group: string;
  version: string;
  /** The plural resource name, as in a path. */
  resource: string;
  kind: string;
  namespaced: boolean;
  short: string;
  column: ColumnId;
  /** Where the kind sorts inside a cell and a graph column. */
  order: number;
  read: ReadMode;
}

/* ---------- Metadata and table rows ---------- */

export interface OwnerRef {
  group: string;
  kind: string;
  name: string;
}

/** What every object says about itself in any form of a read: metadata only. */
export interface Meta {
  uid: string;
  resourceVersion: string;
  name: string;
  namespace: string;
  labels: Readonly<Record<string, string>>;
  owner: OwnerRef | null;
  created: number | null;
  edited: number | null;
  generation: number;
  revision: string;
  isDefault: boolean;
}

export interface PodRow {
  of: 'pod';
  /** Column Ready, "1/2". */
  ready: number;
  containers: number;
  /** Column Status: the reason the server writes, "Running", "CrashLoopBackOff", "Pending". */
  status: string;
  /** Column Restarts, the count without the "(5m ago)" after it. */
  restarts: number;
  /** Column IP; empty when the server writes <none>. */
  ip: string;
  /** Column Node; empty when the pod has none yet. */
  node: string;
}

export interface ReplicaSetRow {
  of: 'replicaset';
  /** Column Desired: spec.replicas. */
  desired: number;
  /** Column Ready: status.readyReplicas. */
  ready: number;
  /** Column Images, as printed. */
  images: readonly string[];
}

export type Row = PodRow | ReplicaSetRow;

/* ---------- Full objects ---------- */

export interface Amounts {
  /** Cores. Null when unset. */
  cpu: number | null;
  /** Bytes. Null when unset. */
  memory: number | null;
}

export interface NamedRef {
  name: string;
  /** An optional reference that is absent is not drawn as missing. */
  optional: boolean;
}

export interface PodTemplate {
  images: readonly string[];
  requests: Amounts;
  limits: Amounts;
  /** The memory request and limit as written, or added up and written as Mi or Gi. Empty when unset. */
  memoryText: { request: string; limit: string };
  serviceAccount: string;
  configMaps: readonly NamedRef[];
  secrets: readonly NamedRef[];
  claims: readonly string[];
}

export interface LabelSelector {
  matchLabels: Readonly<Record<string, string>>;
  matchExpressions: readonly { key: string; operator: string; values: readonly string[] }[];
}

export interface Subject {
  kind: string;
  namespace: string;
  name: string;
}

/**
 * What a full read of one object keeps. Nothing else of the object is held.
 */
export type Spec =
  | {
      of: 'Deployment' | 'StatefulSet' | 'DaemonSet';
      /** Pods wanted. */
      replicas: number;
      ready: number;
      updated: number;
      /** status.replicas: old and new pods together while rolling. */
      current: number;
      observedGeneration: number;
      /** StatefulSet: whether status.updateRevision differs from status.currentRevision. */
      revisionPending: boolean;
      /** StatefulSet: status.updateRevision. */
      updateRevision: string;
      /** How pods are replaced: spec.strategy.type, spec.updateStrategy.type or spec.podManagementPolicy. */
      strategy: string;
      /** spec.strategy.rollingUpdate.maxUnavailable, or a DaemonSet's spec.updateStrategy.rollingUpdate.maxUnavailable. */
      maxUnavailable: string;
      /** StatefulSet: spec.volumeClaimTemplates[].metadata.name. */
      claimTemplates: readonly string[];
      template: PodTemplate;
    }
  | {
      of: 'CronJob';
      schedule: string;
      suspend: boolean;
      lastSchedule: number | null;
      lastSuccess: number | null;
      active: number;
      template: PodTemplate;
    }
  | {
      of: 'Job';
      completions: number;
      succeeded: number;
      failed: boolean;
      active: number;
      started: number | null;
      completed: number | null;
      backoffLimit: number;
      template: PodTemplate;
    }
  | {
      of: 'Node';
      ready: boolean;
      unschedulable: boolean;
      kubelet: string;
      allocatable: Amounts & { pods: number | null };
      /** status.capacity as written. */
      cpuText: string;
      memoryText: string;
    }
  | {
      of: 'Service';
      type: string;
      clusterIP: string;
      externalName: string;
      ports: readonly { port: number; targetPort: string; protocol: string }[];
      selector: Readonly<Record<string, string>>;
    }
  | {
      of: 'Ingress';
      hosts: readonly string[];
      services: readonly string[];
      tlsSecrets: readonly string[];
      className: string;
      addresses: readonly string[];
    }
  | { of: 'NetworkPolicy'; selector: LabelSelector; incoming: boolean; outgoing: boolean; ingressRules: number; egressRules: number }
  | { of: 'IngressClass'; controller: string }
  | { of: 'ConfigMap'; keys: number; bytes: number }
  | { of: 'PersistentVolumeClaim'; phase: string; size: string; storageClass: string; volume: string; accessModes: readonly string[] }
  | {
      of: 'PersistentVolume';
      size: string;
      claim: { namespace: string; name: string } | null;
      reclaimPolicy: string;
      storageClass: string;
      driver: string;
      phase: string;
    }
  | { of: 'StorageClass'; provisioner: string; diskType: string; canGrow: boolean; reclaimPolicy: string }
  | { of: 'Role' | 'ClusterRole'; rules: number; writable: readonly string[]; canWrite: boolean; builtin: boolean }
  | { of: 'RoleBinding' | 'ClusterRoleBinding'; role: { kind: string; name: string }; subjects: readonly Subject[] }
  | {
      of: 'HorizontalPodAutoscaler';
      target: OwnerRef;
      min: number;
      max: number;
      current: number;
      cpuNow: number | null;
      cpuGoal: number | null;
    }
  | {
      of: 'PodDisruptionBudget';
      allowed: number;
      healthy: number;
      desired: number;
      expected: number;
      /** Null when spec.selector is unset: the budget covers no pod. */
      selector: LabelSelector | null;
    }
  | { of: 'ResourceQuota'; amounts: readonly { name: string; used: number; hard: number; hardText: string }[] }
  | { of: 'PriorityClass'; value: number; globalDefault: boolean }
  | {
      of: 'Certificate';
      ready: boolean;
      notAfter: number | null;
      renewal: number | null;
      lastFailure: number | null;
      host: string;
      issuer: OwnerRef;
      secretName: string;
    }
  | { of: 'ClusterIssuer'; ready: boolean; acmeServer: string; ca: boolean }
  | {
      of: 'SRETrigger';
      mode: string;
      watches: string;
      cron: string;
      zone: string;
      cooldown: string;
      lastFired: number | null;
      /** The Valid condition is False. */
      invalid: boolean;
    }
  | { of: 'SREConfig'; mode: string; triggersPaused: boolean; changedBy: string }
  | { of: 'EndpointSlice'; service: string; ready: number; total: number }
  /* A custom resource the page has no card for of its own: its Ready or Available condition. */
  | { of: 'custom'; condition: { type: 'Ready' | 'Available'; status: boolean; reason: string } | null };

/* ---------- One object ---------- */

/** How much the page knows about an object. */
export type Detail =
  | { level: 'meta'; meta: Meta }
  | { level: 'row'; meta: Meta; row: Row }
  | { level: 'full'; meta: Meta; spec: Spec }
  /** A Secret: known only because another object names it. */
  | { level: 'named' }
  /** Named by another object, and not in the lists. */
  | { level: 'missing' }
  /** Not in the cluster: an open change would create it. */
  | { level: 'proposed'; change: string };

/** An object as read, before the links are worked out. */
export interface ReadObject {
  kind: KindId;
  detail: Extract<Detail, { level: 'meta' | 'row' | 'full' }>;
}

/** One card's object: exactly what layout needs, and what is known beyond that. */
export interface ClusterObject {
  key: ObjectKey;
  kindId: KindId;
  group: string;
  kind: string;
  /** Empty for a cluster-scoped object. */
  namespace: string;
  name: string;
  short: string;
  column: ColumnId;
  order: number;
  labels: Readonly<Record<string, string>>;
  /** The controller that owns it, when that object is on the page. */
  owner: ObjectKey | null;
  detail: Detail;
}

export interface Usage {
  cpu: number | null;
  memory: number | null;
}

export interface PodFacts {
  started: number | null;
  /** The pod's own requests and limits (spec.containers[].resources). */
  template: PodTemplate;
  /** lastState.terminated of the container that restarted most. */
  lastStop: { reason: string; exitCode: number } | null;
}
