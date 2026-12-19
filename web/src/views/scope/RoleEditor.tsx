import { useEffect, useId, useState } from 'react';

import { ApiError } from '../../api/errors';
import type { ScopePreview } from '../../api/exec';
import type { ClusterRole } from '../../api/k8s';
import { ErrorNotice } from '../../components/ErrorNotice';
import { HighRiskFlag } from '../../components/HighRiskFlag';
import { PermissionGate } from '../../components/PermissionGate';
import { Text } from '../../components/Text';
import { useServices } from '../../services';
import { Diff } from '../proposals/RequestView';
import { parseRole, roleToYaml } from './roleYaml';

export const ROLE_UPDATE_CHECK = {
  verb: 'update',
  group: 'rbac.authorization.k8s.io',
  resource: 'clusterroles',
  name: 'kaddie-agent-read',
} as const;

interface Checked {
  text: string;
  result: ScopePreview;
  role: Record<string, unknown>;
}

const asApiError = (e: unknown, what: string): ApiError => (e instanceof ApiError ? e : new ApiError(0, 'Unknown', `${what} failed`));

function ruleSummary(role: Record<string, unknown>, index: number): string {
  const rules = Array.isArray(role.rules) ? (role.rules as unknown[]) : [];
  const rule = rules[index];
  if (typeof rule !== 'object' || rule === null) return `Rule ${index + 1}`;
  const r = rule as { apiGroups?: unknown; resources?: unknown };
  const list = (v: unknown) => (Array.isArray(v) ? v.map(String).join(', ') : '');
  return `Rule ${index + 1} (groups: ${list(r.apiGroups) || 'none'}; resources: ${list(r.resources) || 'none'})`;
}

export function problemReasons(result: ScopePreview, role: Record<string, unknown>): string[] {
  return result.problems.map((p) => `${p.rule < 0 ? 'The role as a whole' : ruleSummary(role, p.rule)}: ${p.problem}`);
}

export function RoleEditor({ role, onApplied }: { role: ClusterRole; onApplied: () => void }) {
  const { exec, k8s } = useServices();
  const version = role.metadata.resourceVersion ?? '';
  const [text, setText] = useState(() => roleToYaml(role));
  const [seededFor, setSeededFor] = useState(version);
  const [problem, setProblem] = useState<string | null>(null);
  const [checked, setChecked] = useState<Checked | null>(null);
  const [confirmed, setConfirmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const areaId = useId();
  const helpId = useId();
  const confirmId = useId();

  useEffect(() => {
    if (version === seededFor) return;
    setText(roleToYaml(role));
    setSeededFor(version);
    setChecked(null);
    setConfirmed(false);
    setProblem(null);
  }, [role, version, seededFor]);

  const dryRun = async () => {
    setError(null);
    setNotice(null);
    setChecked(null);
    setConfirmed(false);
    const parsed = parseRole(text);
    if (!parsed.ok) {
      setProblem(parsed.error);
      return;
    }
    setProblem(null);
    setBusy(true);
    try {
      setChecked({ text, role: parsed.role, result: await exec.scopePreview(parsed.role) });
    } catch (e) {
      setError(asApiError(e, 'the dry run'));
    } finally {
      setBusy(false);
    }
  };

  const fresh = checked !== null && checked.text === text;
  const reasons = fresh ? problemReasons(checked.result, checked.role) : [];
  const risky = fresh && checked.result.highRisk;
  const dryOk = fresh && checked.result.dryRun.ok;
  const changes = fresh ? checked.result.diff.length : 0;
  const canApply = dryOk && changes > 0 && (!risky || confirmed);

  const apply = async () => {
    if (!fresh || !canApply) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      await k8s.putAgentReadRole(checked.role);
      setChecked(null);
      setConfirmed(false);
      setNotice('The role was applied.');
      onApplied();
    } catch (e) {
      const err = asApiError(e, 'applying the role');
      if (err.status === 409) {
        setChecked(null);
        setConfirmed(false);
        setNotice('The role changed since you loaded it, so nothing was applied. It was reloaded: check your edit against the new role and dry run again.');
        onApplied();
      } else {
        setError(err);
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <section aria-label="Role editor">
      <h2>Edit the role</h2>
      <p id={helpId} className="muted">
        Edit the whole ClusterRole kaddie-agent-read. Dry run checks the edit on the server as you and shows what it would change and whether
        it breaks the read-role rule. Apply sends it with the resource version you loaded, so a role that changed meanwhile is refused.
      </p>
      <div className="field">
        <label htmlFor={areaId}>Role (YAML)</label>
        <textarea
          id={areaId}
          className="yaml-editor"
          rows={18}
          spellCheck={false}
          value={text}
          aria-describedby={helpId}
          aria-invalid={problem !== null}
          onChange={(e) => {
            setText(e.target.value);
            setProblem(null);
            setNotice(null);
            setConfirmed(false);
          }}
        />
      </div>
      {problem ? (
        <p role="alert" className="field-error">
          <Text value={problem} />
        </p>
      ) : null}
      {error ? <ErrorNotice error={error} doing="check or apply the role" /> : null}
      {notice ? (
        <p role="status" className="notice-ok">
          <Text value={notice} />
        </p>
      ) : null}

      {fresh ? (
        <div aria-label="Dry run result" role="region">
          <h3>Dry run</h3>
          {checked.result.dryRun.ok ? (
            <p role="status">The API server accepts this role.</p>
          ) : (
            <p role="alert" className="field-error">
              The API server would refuse it
              {checked.result.dryRun.status ? ` (${checked.result.dryRun.status}${checked.result.dryRun.reason ? ` ${checked.result.dryRun.reason}` : ''})` : ''}
              {checked.result.dryRun.message ? (
                <>
                  : <Text value={checked.result.dryRun.message} />
                </>
              ) : null}
            </p>
          )}
          {checked.result.dryRun.ok ? <Diff diff={checked.result.diff} /> : null}
          {risky ? (
            <div className="risk-block">
              <HighRiskFlag banner reasons={reasons} />
              <p>
                <input id={confirmId} type="checkbox" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} />{' '}
                <label htmlFor={confirmId}>I have read these high-risk reasons and confirm applying this role.</label>
              </p>
            </div>
          ) : null}
        </div>
      ) : null}

      <div className="action">
        <PermissionGate check={ROLE_UPDATE_CHECK}>
          {(g) => (
            <>
              <button type="button" disabled={g.disabled || busy} aria-describedby={g.describedBy} onClick={() => void dryRun()}>
                Dry run
              </button>{' '}
              <button
                type="button"
                className="primary"
                disabled={g.disabled || busy || !canApply}
                aria-describedby={g.describedBy}
                onClick={() => void apply()}
              >
                Apply role
              </button>
            </>
          )}
        </PermissionGate>
      </div>
      {risky && !confirmed ? <p className="muted">Apply stays off until you confirm the high-risk reasons.</p> : null}
    </section>
  );
}
