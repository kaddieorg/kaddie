import type { ObjectRefData } from './types';

export type Obj = Record<string, unknown>;

export const isObj = (v: unknown): v is Obj => typeof v === 'object' && v !== null && !Array.isArray(v);
export const obj = (v: unknown): Obj => (isObj(v) ? v : {});
export const str = (v: unknown): string => (typeof v === 'string' ? v : '');
export const num = (v: unknown): number => (typeof v === 'number' && Number.isFinite(v) ? v : 0);
export const arr = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);
export const strs = (v: unknown): string[] => arr(v).filter((x): x is string => typeof x === 'string');

function objectRefOf(v: unknown): ObjectRefData | null {
  const o = obj(v);
  const kind = str(o.kind);
  const name = str(o.name);
  if (!kind || !name) return null;
  return { apiGroup: str(o.apiGroup), kind, namespace: str(o.namespace), name };
}

export function objectRefs(v: unknown): ObjectRefData[] {
  return arr(v).flatMap((x) => {
    const r = objectRefOf(x);
    return r ? [r] : [];
  });
}

export function splitApiVersion(apiVersion: string): { group: string; version: string } {
  const i = apiVersion.indexOf('/');
  return i === -1 ? { group: '', version: apiVersion } : { group: apiVersion.slice(0, i), version: apiVersion.slice(i + 1) };
}
