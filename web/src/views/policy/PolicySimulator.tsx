import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent } from 'react';
import { useSearchParams } from 'react-router-dom';
import { parse } from 'yaml';

import { ApiError } from '../../api/errors';
import { policyApi, type SimRequest, type SimulateResponse } from '../../api/policy';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { HighRiskFlag } from '../../components/HighRiskFlag';
import { Text } from '../../components/Text';
import { routes } from '../../routes';
import { useServices } from '../../services';
import { useLoad } from '../system/useLoad';
import { FindingList } from '../proposals/Findings';
import { decodeRequest, REQUESTS_OF, type RequestFields } from '../proposals/model';
import { Diff } from '../proposals/RequestView';

const VERBS = ['create', 'patch', 'delete'];
const PATCH_TYPES = ['application/json-patch+json', 'application/merge-patch+json', 'application/strategic-merge-patch+json'];

interface Form {
  verb: string;
  apiVersion: string;
  resource: string;
  subresource: string;
  namespace: string;
  name: string;
  patchType: string;
  body: string;
}

const EMPTY: Form = { verb: 'patch', apiVersion: '', resource: '', subresource: '', namespace: '', name: '', patchType: PATCH_TYPES[1]!, body: '' };

function prettyBody(body: string): string {
  try {
    return JSON.stringify(JSON.parse(body), null, 2);
  } catch {
    return body;
  }
}

const formOf = (r: RequestFields): Form => ({ ...r, body: prettyBody(r.body) });

/** The body as the proposal holds it: a JSON string. YAML is accepted and converted; the text is otherwise sent as typed. */
function bodyOf(text: string): { ok: true; body: string } | { ok: false; error: string } {
  if (text.trim() === '') return { ok: true, body: '' };
  try {
    JSON.parse(text);
    return { ok: true, body: text };
  } catch {
    // not JSON: try YAML
  }
  try {
    const v: unknown = parse(text);
    if (typeof v !== 'object' || v === null) return { ok: false, error: 'The body must be a JSON or YAML object (or a list, for a JSON Patch).' };
    return { ok: true, body: JSON.stringify(v) };
  } catch (e) {
    return { ok: false, error: `The body is neither valid JSON nor valid YAML: ${e instanceof Error ? e.message.split('\n')[0] : 'parse error'}` };
  }
}

function requestOf(f: Form, body: string): SimRequest {
  const r: SimRequest = { verb: f.verb, apiVersion: f.apiVersion.trim(), resource: f.resource.trim() };
  if (f.subresource.trim()) r.subresource = f.subresource.trim();
  if (f.namespace.trim()) r.namespace = f.namespace.trim();
  if (f.name.trim()) r.name = f.name.trim();
  if (f.verb === 'patch') r.patchType = f.patchType;
  if (f.verb !== 'delete' && body) r.body = body;
  return r;
}

function Field({ label, value, onChange, hint }: { label: string; value: string; onChange: (v: string) => void; hint?: string }) {
  const id = useId();
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <input id={id} type="text" value={value} onChange={(e) => onChange(e.target.value)} autoComplete="off" spellCheck={false} {...(hint ? { placeholder: hint } : {})} />
    </div>
  );
}

function Results({ result }: { result: SimulateResponse }) {
  const { static: st, exact } = result;
  const exactFindings = exact.findings ?? [];
  const admission = exact.admission ?? [];
  return (
    <>
      <p role="note">
        The harness and the proposal lists use the static evaluation. Executors use the exact one. A request can be flagged by one and not the other.
      </p>
      <div className="sim-side">
        <section aria-label="Static evaluation">
          <h2>Static evaluation</h2>
          <p className="muted">From the request alone, as kaddie-tools and the proposal lists compute it.</p>
          {st.findings.length > 0 ? <FindingList findings={st.findings} /> : <p>No built-in protection matched: not high risk.</p>}
          <h3>Changed fields the analysis assumed</h3>
          {(st.assumedChanges ?? []).length > 0 ? (
            <ul>
              {(st.assumedChanges ?? []).map((c, i) => (
                <li key={i}>
                  <code>
                    <Text value={c.path || '(the object itself)'} />
                  </code>
                  {c.subtree ? ' and everything beneath it' : ''}
                </li>
              ))}
            </ul>
          ) : (
            <p className="muted">None.</p>
          )}
        </section>
        <section aria-label="Exact evaluation">
          <h2>Exact evaluation</h2>
          {exact.available ? (
            <>
              <p className="muted">From a server-side dry run as you (dryRun=All): nothing was written.</p>
              {exactFindings.length > 0 ? <FindingList findings={exactFindings} /> : <p>No built-in protection matched the real changes: not high risk.</p>}
              <h3>Changed fields</h3>
              <Diff diff={exact.changes ?? []} />
              <h3>Changes made by admission</h3>
              {admission.length > 0 ? <Diff diff={admission} /> : <p className="muted">Admission changed nothing.</p>}
            </>
          ) : (
            <div className="notice" role="status">
              <p>
                <strong>Exact evaluation is not available.</strong> <Text value={exact.reason ?? 'The dry run could not be made.'} />
              </p>
            </div>
          )}
        </section>
      </div>
    </>
  );
}

export function PolicySimulator() {
  const { api, exec } = useServices();
  const policy = useMemo(() => policyApi(api), [api]);
  const [params] = useSearchParams();
  const preload = params.get('proposal') ?? '';
  const preloadIndex = Number.parseInt(params.get('request') ?? '0', 10);
  useEffect(() => {
    document.title = 'Policy simulator · Kaddie';
  }, []);

  const [form, setForm] = useState<Form>(EMPTY);
  const set = (k: keyof Form) => (v: string) => setForm((f) => ({ ...f, [k]: v }));
  const [bodyError, setBodyError] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const [result, setResult] = useState<SimulateResponse | null>(null);
  const [loadedFrom, setLoadedFrom] = useState('');
  const [preloadError, setPreloadError] = useState('');
  const run = useRef<AbortController | null>(null);

  const proposals = useLoad(useCallback((s: AbortSignal) => exec.listProposals({ limit: 100, signal: s }), [exec]));

  const clear = () => {
    run.current?.abort();
    setResult(null);
    setError(null);
    setBusy(false);
  };
  const load = (name: string, index: number, r: RequestFields) => {
    clear();
    setForm(formOf(r));
    setBodyError('');
    setLoadedFrom(`request ${index + 1} of proposal ${name}`);
  };

  useEffect(() => {
    if (!preload) return;
    const ctl = new AbortController();
    exec.getProposal(preload, ctl.signal).then(
      (v) => {
        const r = REQUESTS_OF(v.proposal)[Number.isInteger(preloadIndex) ? preloadIndex : 0];
        if (!r) setPreloadError(`Proposal ${preload} has no request ${preloadIndex + 1}.`);
        else load(preload, preloadIndex, decodeRequest(r));
      },
      (e: unknown) => !ctl.signal.aborted && setPreloadError(e instanceof ApiError && e.status === 404 ? `No proposal named ${preload}.` : `Proposal ${preload} could not be read.`),
    );
    return () => ctl.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [preload, preloadIndex, exec]);

  useEffect(() => () => run.current?.abort(), []);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const body = bodyOf(form.body);
    if (!body.ok) {
      setBodyError(body.error);
      return;
    }
    setBodyError('');
    run.current?.abort();
    const ctl = new AbortController();
    run.current = ctl;
    setBusy(true);
    setError(null);
    policy.simulate(requestOf(form, body.body), ctl.signal).then(
      (r) => {
        if (ctl.signal.aborted) return;
        setResult(r);
        setBusy(false);
      },
      (err: unknown) => {
        if (ctl.signal.aborted) return;
        setResult(null);
        setError(err instanceof ApiError ? err : new ApiError(0, 'Unknown', 'the simulation failed'));
        setBusy(false);
      },
    );
  };

  const items = proposals.state.status === 'ready' ? proposals.state.value.items.filter((v) => REQUESTS_OF(v.proposal).length > 0) : [];

  return (
    <div className="view">
      <h1>Policy simulator</h1>
      <p>
        Test one request against the <AppLink to={routes.policy()}>built-in protections</AppLink> before the agent runs into them. Nothing is created
        or written: the only call to the cluster beyond reads is a dry run, as you.
      </p>
      <form aria-label="Request to simulate" onSubmit={submit}>
        {loadedFrom ? (
          <p role="status">
            Loaded <Text value={loadedFrom} />.
          </p>
        ) : null}
        {preloadError ? (
          <p role="alert">
            <Text value={preloadError} />
          </p>
        ) : null}
        <div className="field">
          <label htmlFor="sim-verb">Verb</label>
          <select id="sim-verb" value={form.verb} onChange={(e) => set('verb')(e.target.value)}>
            {VERBS.map((v) => (
              <option key={v}>{v}</option>
            ))}
          </select>
        </div>
        <Field label="apiVersion" value={form.apiVersion} onChange={set('apiVersion')} hint="v1 or apps/v1" />
        <Field label="Resource" value={form.resource} onChange={set('resource')} hint="deployments" />
        <Field label="Subresource" value={form.subresource} onChange={set('subresource')} />
        <Field label="Namespace" value={form.namespace} onChange={set('namespace')} />
        <Field label="Name" value={form.name} onChange={set('name')} />
        {form.verb === 'patch' ? (
          <div className="field">
            <label htmlFor="sim-patch">Patch type</label>
            <select id="sim-patch" value={form.patchType} onChange={(e) => set('patchType')(e.target.value)}>
              {PATCH_TYPES.map((v) => (
                <option key={v}>{v}</option>
              ))}
            </select>
          </div>
        ) : null}
        {form.verb !== 'delete' ? (
          <div className="field">
            <label htmlFor="sim-body">Body (JSON or YAML)</label>
            <textarea id="sim-body" className="sim-body" rows={10} value={form.body} spellCheck={false} onChange={(e) => set('body')(e.target.value)} />
            {bodyError ? (
              <p role="alert">
                <Text value={bodyError} />
              </p>
            ) : null}
          </div>
        ) : null}
        <button type="submit" disabled={busy}>
          {busy ? 'Simulating…' : 'Simulate'}
        </button>
      </form>

      {error ? <ErrorNotice error={error} doing="simulate the request" /> : null}
      {result ? <Results result={result} /> : null}

      <section aria-label="Load from a proposal">
        <h2>Load from a proposal</h2>
        <p>One click loads one request into the form, a high-risk one included.</p>
        {proposals.state.status === 'loading' ? <p role="status">Loading proposals…</p> : null}
        {proposals.state.status === 'error' ? <ErrorNotice error={proposals.state.error} doing="list proposals" onRetry={proposals.reload} /> : null}
        {proposals.state.status === 'ready' && items.length === 0 ? <p className="muted">There are no proposals with requests.</p> : null}
        {items.length > 0 ? (
          <ul className="sim-proposals">
            {items.map((v) => {
              const name = v.proposal.metadata.name;
              const reqs = REQUESTS_OF(v.proposal);
              return (
                <li key={name}>
                  <Text value={name} />
                  {v.highRisk ? <HighRiskFlag /> : null}{' '}
                  {reqs.map((r, i) => (
                    <button key={i} type="button" onClick={() => load(name, i, r)} aria-label={`Load request ${i + 1} of ${name}`}>
                      Load request {i + 1}
                    </button>
                  ))}
                </li>
              );
            })}
          </ul>
        ) : null}
      </section>
    </div>
  );
}
