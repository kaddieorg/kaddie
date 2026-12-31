import { describe, expect, it } from 'vitest';

import { LIMIT_GROUPS, limitAsk, limitText, valueAt } from './limits';

const limit = (key: string) => LIMIT_GROUPS.flatMap((g) => g.limits).find((l) => l.key === key)!;

describe('how a limit reads', () => {
  it('says Never for an expiry of 0, and counts seconds otherwise', () => {
    expect(limitText(limit('expiry'), 0)).toBe('Never');
    expect(limitText(limit('expiry'), 604800)).toBe('604,800 seconds');
  });

  it('says that no waits means waiting is off, not unlimited', () => {
    expect(limitText(limit('waits'), 0)).toBe('Off');
    expect(limitText(limit('waits'), 12)).toBe('12');
  });

  it('shows a duration in days only when it is a whole number of at least two', () => {
    const read = (value: string) => limitText(limit('keep'), value);
    expect(['720h', '168h0m0s', '48h', '24h', '36h', '90m'].map(read)).toEqual(['30 days', '7 days', '2 days', '24h', '36h', '90m']);
  });

  it('says what an unset limit means', () => {
    expect(limitText(limit('retention'), null)).toBe('Forever');
    expect(limitText(limit('turns'), null)).toBe('Not set');
    expect(limitText(limit('retention'), 30)).toBe('30 days');
  });

  it('reads the key the path names, and nothing from a path that is not there', () => {
    const config = { budgets: { global: { maxConcurrentRuns: 10 } }, retentionDays: null };
    expect(valueAt(config, 'budgets.global.maxConcurrentRuns')).toBe(10);
    expect(valueAt(config, 'retentionDays')).toBeNull();
    expect(valueAt(config, 'quotas.human.startsPerHour')).toBeNull();
  });
});

describe('what Change writes', () => {
  it('names the limit, its path, where it lives and its value now', () => {
    expect(limitAsk(limit('keep'), '720h')).toBe('Change the limit “Closed changes are deleted after” (proposalRetention.retention in the ConfigMap kaddie-system/kaddie-sessions), now 720h, to ');
    expect(limitAsk(limit('retention'), null)).toBe('Change the limit “Days a session is kept after its last activity” (retentionDays in the ConfigMap kaddie-system/kaddie-sessions), now unset, to ');
    expect(limitAsk(limit('stored'), 1000)).toBe(
      'Change the limit “Changes kept in the cluster” (spec.hard[count/sreproposals.kaddie.org] in the ResourceQuota kaddie-system/kaddie-proposals), now 1000, to ',
    );
    expect(limitAsk(limit('expiry'), 0)).toBe(
      'Change the limit “Open changes expire after” (proposals.expirySeconds in the ConfigMaps kaddie-system/kaddie-sessions, kaddie-system/kaddie-tools, kaddie-system/kaddie-ui), now 0, to ',
    );
  });
});
