import { parse, stringify } from 'yaml';

import type { ClusterRole } from '../../api/k8s';

/** The role as an operator edits and reads it: the live object without managedFields bookkeeping. */
export function roleToYaml(role: ClusterRole): string {
  const { managedFields: _drop, ...metadata } = role.metadata;
  void _drop;
  return stringify({ ...role, metadata });
}

export type ParsedRole = { ok: true; role: Record<string, unknown> } | { ok: false; error: string };

export function parseRole(text: string): ParsedRole {
  let v: unknown;
  try {
    v = parse(text);
  } catch (e) {
    return { ok: false, error: `The YAML is not valid: ${e instanceof Error ? e.message.split('\n')[0] : 'parse error'}` };
  }
  if (typeof v !== 'object' || v === null || Array.isArray(v)) {
    return { ok: false, error: 'The role must be a YAML mapping: the whole ClusterRole kaddie-agent-read.' };
  }
  return { ok: true, role: v as Record<string, unknown> };
}
