/* What the Logs and YAML reader is about, worked out from the model. Pure. */
import { Document, isMap, isPair, isScalar, visit } from 'yaml';

import type { KubeObject, ResourceAddress } from '../../api/resources';
import type { ObjectKey } from '../../routes';
import { podReady, podsUnder, rolling, statusOf, topOwner } from '../cards';
import { isPlain, isWorkload } from '../engine/face';
import { podRow, specOf, usesOf, type ClusterModel } from '../model';
import type { ClusterObject } from '../types';
import { READER } from '../words';

export interface ReaderSubject {
  /** What the header names and the YAML tab shows: a workload, or a pod that no workload owns. */
  object: ClusterObject;
  /** The pod whose card the reader was opened from. */
  pod: ObjectKey | null;
}

const isPod = (o: ClusterObject) => o.group === '' && o.kind === 'Pod' && isPlain(o);

/** Null for anything with no logs: only workloads and pods have the buttons, and a Secret is never read. */
export function readerSubject(model: ClusterModel, key: ObjectKey): ReaderSubject | null {
  const o = model.objects.get(key);
  if (!o) return null;
  if (isWorkload(o)) return { object: o, pod: null };
  if (!isPod(o)) return null;
  const top = topOwner(model, o);
  return { object: isWorkload(top) ? top : o, pod: o.key };
}

export interface ReaderPod {
  object: ClusterObject;
  /** The status line the pod's own card shows. */
  status: string;
  /** The reader opens on the first of these. */
  notReady: boolean;
}

export function readerPods(model: ClusterModel, subject: ClusterObject, now: number): ReaderPod[] {
  const pods = isPod(subject) ? [model.objects.get(subject.key) ?? subject] : podsUnder(model, subject);
  const changing = rolling(subject);
  return pods.map((object) => {
    const row = podRow(object);
    const notReady = !changing && !!row && !podReady(row) && row.status !== 'Completed' && row.status !== 'Terminating';
    return { object, status: statusOf(model, object, { now }).text, notReady };
  });
}

export function noLogsLine(model: ClusterModel, subject: ClusterObject, pod: ClusterObject | null): string {
  if (!pod) return READER.noPods;
  const row = podRow(pod);
  if (!row || row.status === 'Running' || row.status === 'Completed') return READER.noLines;
  const claims = [...usesOf(model, pod.key), ...usesOf(model, subject.key)].flatMap((u) => (u.verb === 'mounts' ? (model.objects.get(u.key) ?? []) : []));
  const waiting = row.status === 'Pending' && claims.some((c) => specOf(c, 'PersistentVolumeClaim')?.phase === 'Pending');
  return waiting ? READER.waitingForVolume : READER.notStarted;
}

export const usesSecret = (model: ClusterModel, subject: ClusterObject): boolean =>
  usesOf(model, subject.key).some((u) => model.objects.get(u.key)?.kind === 'Secret');

export function addressOf(model: ClusterModel, o: ClusterObject): ResourceAddress | null {
  const kind = model.kinds.get(o.kindId);
  return kind ? { group: kind.group, version: kind.version, resource: kind.resource, namespace: o.namespace, name: o.name } : null;
}

/**
 * The object as `kubectl get -o yaml` writes it, without managedFields. A small map of plain values deep in the
 * object is written on one line: `labels: { app: checkout }`.
 */
export function yamlLines(object: KubeObject): string[] {
  const document = new Document(object);
  document.deleteIn(['metadata', 'managedFields']);
  visit(document, {
    Map(_key, map, path) {
      if (path.filter(isMap).length < 2 || !isPair(path[path.length - 1])) return;
      if (map.items.length > 0 && map.items.length <= 2 && map.items.every((p) => isScalar(p.value))) map.flow = true;
    },
  });
  return document.toString({ lineWidth: 0 }).replace(/\n$/, '').split('\n');
}

export const logLines = (text: string): string[] => (text === '' ? [] : text.replace(/\n$/, '').split('\n'));

export const lineTone = (line: string): '' | 'bad' | 'warn' => (/Killed/.test(line) ? 'bad' : /WARN/.test(line) ? 'warn' : '');
