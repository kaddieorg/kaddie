import { describe, expect, it } from 'vitest';

import { BLANK_SOURCE, kaddieSteps, sourceAsk, sourceOutput, sourceProblems, type SourceForm } from './source';

const loki: SourceForm = { ...BLANK_SOURCE, name: 'loki', url: 'http://loki-mcp.monitoring.svc:8000/mcp' };

describe('what the source form writes', () => {
  it('writes the Secret command and the values for a source with a credential, and offers Kaddie steps 2 and 3', () => {
    const out = sourceOutput(loki, [])!;
    expect(out.secret).toBe('kubectl -n kaddie-system create secret generic tools-loki \\\n  --from-literal=token="$TOKEN"');
    expect(out.yaml).toBe(
      'tools:\n  sources:\n    - name: loki\n      type: mcp\n      url: http://loki-mcp.monitoring.svc:8000/mcp\n      secret: tools-loki\n      auth: { type: bearer, keys: { token: token } }',
    );
    expect(kaddieSteps(out)).toBe('steps 2 and 3');
    expect(sourceAsk('loki', out)).toBe(
      `Add the tool source loki to the running cluster, the way a helm upgrade with these values would. The Secret tools-loki already exists.\n\n${out.yaml}`,
    );
  });

  it('has no Secret step without a credential, and Kaddie can do all of it', () => {
    const out = sourceOutput({ ...loki, auth: 'none' }, [])!;
    expect(out.secret).toBe('');
    expect(out.yaml).not.toContain('secret');
    expect(out.yaml).not.toContain('auth');
    expect(kaddieSteps(out)).toBe('it');
    expect(sourceAsk('loki', out)).not.toContain('Secret');
  });

  it('writes an HTTP tool’s inputs from its path and its query', () => {
    const tool = { name: 'owner', desc: 'Find the team that owns a service.', path: '/services/{service}', query: 'env, region' };
    const { yaml } = sourceOutput({ ...loki, type: 'http', tools: [tool] }, [])!;
    expect(yaml).toContain('required: [service]');
    expect(yaml).toContain('pathParams:\n              service: { input: service }');
    expect(yaml).toContain('queryParams:\n              env: { input: env }\n              region: { input: region }');
  });

  it('writes nothing until every needed field is filled and right', () => {
    expect(sourceOutput(BLANK_SOURCE, [])).toBeNull();
    expect(sourceOutput({ ...loki, type: 'http' }, [])).toBeNull();
    expect(sourceOutput(loki, ['loki'])).toBeNull();
  });

  it('refuses a bad name, a taken one and a plain address outside the cluster', () => {
    expect(Object.keys(sourceProblems({ ...loki, name: 'Loki!' }, []))).toEqual(['name']);
    expect(sourceProblems(loki, ['loki']).name).toBe('A source already has this name.');
    expect(Object.keys(sourceProblems({ ...loki, url: 'http://loki.example.com/mcp' }, []))).toEqual(['url']);
    expect(sourceProblems({ ...loki, url: 'https://loki.example.com/mcp' }, [])).toEqual({});
    expect(Object.keys(sourceProblems({ ...loki, url: 'https://loki.example.com/mcp?token=1' }, []))).toEqual(['url']);
  });
});
