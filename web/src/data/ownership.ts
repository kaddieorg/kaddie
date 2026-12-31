/* The mark a reconciler leaves on an object it deploys from git, read from the object itself. Decides as
   pkg/ownership does; its walk up the owner references is not done here. */
import { obj, str } from '../api/decode';

/** Who deploys an object. */
export interface Mark {
  reconciler: 'Argo CD' | 'Flux Kustomization' | 'Flux HelmRelease';
  /** The Argo CD application, or the namespace/name of the Kustomization or HelmRelease. */
  application: string;
}

/** Names the owner after "by": "Argo CD (application shop)", "Flux Kustomization (flux-system/shop)". */
export function markWords(mark: Mark): string {
  return mark.reconciler === 'Argo CD' ? `Argo CD (application ${mark.application})` : `${mark.reconciler} (${mark.application})`;
}

/** An object as the Kubernetes API returns it. Items of a list carry no kind, so the caller says what it is. */
export interface Markable {
  metadata?: { name?: string; namespace?: unknown; labels?: unknown; annotations?: unknown };
}

const FLUX = [
  ['Flux Kustomization', 'kustomize.toolkit.fluxcd.io/'],
  ['Flux HelmRelease', 'helm.toolkit.fluxcd.io/'],
] as const;

/** The mark on `object`, or null when it carries none. */
export function markOf(object: Markable, type: { group: string; kind: string }): Mark | null {
  const application = argoApplication(object, type);
  if (application) return { reconciler: 'Argo CD', application };
  const labels = obj(object.metadata?.labels);
  for (const [reconciler, prefix] of FLUX) {
    const name = str(labels[`${prefix}name`]);
    const namespace = str(labels[`${prefix}namespace`]);
    if (name && namespace) return { reconciler, application: `${namespace}/${name}` };
  }
  return null;
}

/**
 * Reads the tracking id, <application>:<group>/<kind>:<namespace>/<name>. An id that names another object was copied
 * along with the annotations and is no mark. For a cluster-scoped object Argo CD writes the application's destination
 * namespace, so the namespace counts only when the object has one.
 */
function argoApplication({ metadata }: Markable, { group, kind }: { group: string; kind: string }): string {
  const [application, rest] = cut(str(obj(metadata?.annotations)['argocd.argoproj.io/tracking-id']), ':');
  const [type, address] = cut(rest, ':');
  const [namespace, name] = cut(address, '/');
  const own = str(metadata?.namespace);
  const same = type === `${group}/${kind}` && name === str(metadata?.name) && (!own || namespace === own);
  return same ? application : '';
}

/** What is before and after the first `separator`. */
function cut(text: string, separator: string): [string, string] {
  const at = text.indexOf(separator);
  return at === -1 ? [text, ''] : [text.slice(0, at), text.slice(at + 1)];
}
