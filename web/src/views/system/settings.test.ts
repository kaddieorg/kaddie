import { describe, expect, it } from 'vitest';

import { fieldChanges, mergeDiff, parseSettings, settingsOf, toYaml } from './settings';

describe('settings editor model', () => {
  it('keeps only the settings fields of the spec, never the kill switch', () => {
    const spec = { mode: 'Halted', reason: 'x', changedBy: 'a', triggersPaused: true, api: { enabled: true }, repositories: [{ name: 'r', targetBranch: 'main' }] };
    expect(settingsOf(spec)).toEqual({ api: { enabled: true }, repositories: [{ name: 'r', targetBranch: 'main' }] });
    expect(toYaml(settingsOf(spec))).not.toMatch(/mode|reason|changedBy|triggersPaused/);
  });

  it.each(['mode', 'reason', 'changedBy', 'triggersPaused'])('refuses %s in the editor text, naming it', (key) => {
    const r = parseSettings(`${key}: x\napi:\n  enabled: true\n`);
    expect(r.ok).toBe(false);
    if (!r.ok) expect(r.error).toContain(key);
  });

  it('refuses unknown fields, non-mappings and invalid YAML with a reason', () => {
    expect(parseSettings('foo: 1')).toMatchObject({ ok: false });
    expect(parseSettings('- a\n- b')).toMatchObject({ ok: false });
    const bad = parseSettings('api: [unclosed');
    expect(bad).toMatchObject({ ok: false });
    expect(bad.ok === false && bad.error).toContain('not valid');
  });

  it('builds a merge patch of only what changed, with removed keys as null and lists replaced whole', () => {
    const before = { api: { enabled: true }, repositories: [{ name: 'a', targetBranch: 'main' }] };
    expect(mergeDiff(before, { api: { enabled: false }, repositories: [{ name: 'a', targetBranch: 'main' }] })).toEqual({ api: { enabled: false } });
    expect(mergeDiff(before, { repositories: [{ name: 'a', targetBranch: 'main' }] })).toEqual({ api: null });
    expect(mergeDiff(before, { api: { enabled: true }, repositories: [{ name: 'a', targetBranch: 'main' }, { name: 'b' }] })).toEqual({ repositories: [{ name: 'a', targetBranch: 'main' }, { name: 'b' }] });
    expect(mergeDiff(before, before)).toEqual({});
  });

  it('lists leaf field changes with added and removed marked by absence', () => {
    expect(fieldChanges({ api: { enabled: true } }, { api: { enabled: false }, repositories: [] })).toEqual([
      { path: 'api.enabled', before: true, after: false, admission: false },
      { path: 'repositories', after: [], admission: false },
    ]);
  });
});
