import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react';

import type { ClusterRole, RbacRule } from '../../api/k8s';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { Text } from '../../components/Text';
import { routes } from '../../routes';
import { useServices } from '../../services';
import { useLoad } from '../../hooks/useLoad';
import {
  agentStatus,
  discoverTypes,
  groupLabel,
  loadProposals,
  loadRole,
  NEEDS_READ_ACCESS,
  openReadProposals,
  typeKey,
  type RoleState,
} from './model';
import { RoleEditor } from './RoleEditor';
import { roleToYaml } from './roleYaml';

const list = (v: string[] | undefined): string => (v ?? []).join(', ');

function OwnershipLine({ mode }: { mode: string | null }) {
  if (mode === 'cluster') {
    return (
      <p>
        Ownership mode: <strong>cluster</strong>. Extending the agent’s read role means executing a read proposal in the review view, or editing the
        role here. Both write the ClusterRole kaddie-agent-read directly.
      </p>
    );
  }
  if (mode === 'git') {
    return (
      <p>
        Ownership mode: <strong>git</strong>. Extending the agent’s read role means merging a pull request to the read-role file. Nothing here
        writes the role.
      </p>
    );
  }
  return (
    <p>
      Ownership mode: <Text value={mode ?? 'unknown'} />. This mode is not one kaddie-ui knows, so it offers no way to change the role.
    </p>
  );
}

function RulesTable({ rules }: { rules: RbacRule[] }) {
  if (rules.length === 0) return <p className="muted">The role has no rules: the agent can read nothing.</p>;
  return (
    <table className="result-table">
      <caption className="visually-hidden">Rules of kaddie-agent-read</caption>
      <thead>
        <tr>
          <th scope="col">Rule</th>
          <th scope="col">API groups</th>
          <th scope="col">Resources</th>
          <th scope="col">Verbs</th>
          <th scope="col">Other</th>
        </tr>
      </thead>
      <tbody>
        {rules.map((r, i) => {
          const other = [
            r.resourceNames ? `resourceNames: ${list(r.resourceNames)}` : '',
            r.nonResourceURLs ? `nonResourceURLs: ${list(r.nonResourceURLs)}` : '',
          ].filter(Boolean);
          return (
            <tr key={i}>
              <th scope="row">{i + 1}</th>
              <td>
                <Text value={list((r.apiGroups ?? []).map(groupLabel))} />
              </td>
              <td>
                <Text value={list(r.resources)} />
              </td>
              <td>
                <Text value={list(r.verbs)} />
              </td>
              <td>{other.length > 0 ? <Text value={other.join('; ')} /> : null}</td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

export function ScopeView() {
  const { k8s, exec, auth } = useServices();
  useEffect(() => {
    document.title = 'Read-scope manager · Kaddie';
  }, []);

  const config = useLoad(useCallback(() => auth.loadConfig(), [auth]));
  const discovery = useLoad(useCallback((s: AbortSignal) => discoverTypes(k8s, s), [k8s]));
  const proposals = useLoad(useCallback((s: AbortSignal) => loadProposals(exec, s), [exec]));
  const roleLoad = useLoad(useCallback((s: AbortSignal) => loadRole(k8s, s), [k8s]));
  const [filter, setFilter] = useState('');
  const filterId = useId();

  const lastRole = useRef<RoleState | null>(null);
  if (roleLoad.state.status === 'ready') lastRole.current = roleLoad.state.value;
  const role: RoleState | null =
    roleLoad.state.status === 'ready' ? roleLoad.state.value : roleLoad.state.status === 'loading' ? lastRole.current : null;

  const mode = config.state.status === 'ready' ? config.state.value.agentReadOwnership : null;
  const expiry = config.state.status === 'ready' ? config.state.value.proposalExpirySeconds : 0;
  const open = useMemo(
    () => (proposals.state.status === 'ready' ? openReadProposals(proposals.state.value, expiry, Date.now()) : []),
    [proposals.state, expiry],
  );
  const proposed = useMemo(() => new Set(open.map((p) => typeKey(p.type))), [open]);
  const liveRole: ClusterRole | null = role?.status === 'ready' ? role.role : null;
  const rules = useMemo<RbacRule[] | null>(() => (liveRole ? (liveRole.rules ?? []) : null), [liveRole]);
  const needsAccess = role?.status === 'needs-access';

  const rows = useMemo(() => {
    if (discovery.state.status !== 'ready') return [];
    const q = filter.trim().toLowerCase();
    return discovery.state.value.types
      .map((t) => ({ t, status: agentStatus(t, rules, proposed) }))
      .filter(({ t }) => !q || `${groupLabel(t.group)} ${t.resource} ${t.kind}`.toLowerCase().includes(q));
  }, [discovery.state, rules, proposed, filter]);

  return (
    <div className="view scope-view">
      <h1>Read-scope manager</h1>
      <p className="muted">What the agent can read, what it has asked to read, and how to extend the role it reads with.</p>
      <OwnershipLine mode={mode} />

      <section aria-label="Types">
        <h2>Types</h2>
        {needsAccess ? (
          <p role="note" className="notice">
            <strong>{NEEDS_READ_ACCESS}.</strong> Without it kaddie-ui can’t tell which types the agent already covers, so it shows only the types
            with an open read proposal and the rest.
          </p>
        ) : null}
        {roleLoad.state.status === 'error' ? (
          <ErrorNotice error={roleLoad.state.error} doing="read kaddie-agent-read" onRetry={roleLoad.reload} />
        ) : null}
        {discovery.state.status === 'loading' ? <p aria-busy="true">Reading the API types from the cluster…</p> : null}
        {discovery.state.status === 'error' ? (
          <ErrorNotice error={discovery.state.error} doing="list the API types" onRetry={discovery.reload} />
        ) : null}
        {discovery.state.status === 'ready' ? (
          <>
            {discovery.state.value.failedGroups.length > 0 ? (
              <p role="note">
                Some API groups could not be listed and are missing here: <Text value={discovery.state.value.failedGroups.join(', ')} />.
              </p>
            ) : null}
            {rules !== null ? (
              <p className="muted">
                Status: <strong>readable</strong> when a rule of kaddie-agent-read lists the type; <strong>read-proposed</strong> when an open read
                proposal names it; otherwise <strong>type-only</strong>.
              </p>
            ) : (
              <p className="muted">
                Status: <strong>read-proposed</strong> when an open read proposal names the type; otherwise <strong>type-only</strong>.
              </p>
            )}
            <div className="field">
              <label htmlFor={filterId}>Filter types</label>
              <input id={filterId} type="search" value={filter} onChange={(e) => setFilter(e.target.value)} />
            </div>
            <table className="result-table">
              <caption className="visually-hidden">API types and the agent’s status for each</caption>
              <thead>
                <tr>
                  <th scope="col">Group</th>
                  <th scope="col">Resource</th>
                  <th scope="col">Kind</th>
                  <th scope="col">Agent status</th>
                </tr>
              </thead>
              <tbody>
                {rows.map(({ t, status }) => (
                  <tr key={typeKey(t)}>
                    <td>
                      <Text value={groupLabel(t.group)} />
                    </td>
                    <td>
                      <Text value={t.resource} />
                    </td>
                    <td>
                      <Text value={t.kind} />
                    </td>
                    <td>{status}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            {rows.length === 0 ? <p className="muted">No type matches.</p> : null}
          </>
        ) : null}
      </section>

      <section aria-label="Read proposals">
        <h2>Read proposals</h2>
        <p>
          Executing a read proposal needs <code>patch</code> on <code>clusterroles</code> named <code>kaddie-agent-read</code>. Because Kubernetes
          stops anyone granting access they don’t hold, it also needs your own read access to the kind being added. Executing happens in the review
          view.
        </p>
        {proposals.state.status === 'loading' ? <p aria-busy="true">Reading proposals…</p> : null}
        {proposals.state.status === 'error' ? (
          <ErrorNotice error={proposals.state.error} doing="list proposals" onRetry={proposals.reload} />
        ) : null}
        {proposals.state.status === 'ready' && open.length === 0 ? <p className="muted">No read proposal is open.</p> : null}
        {open.length > 0 ? (
          <table className="result-table">
            <caption className="visually-hidden">Open read proposals</caption>
            <thead>
              <tr>
                <th scope="col">Group</th>
                <th scope="col">Resource</th>
                <th scope="col">Asked in session</th>
                <th scope="col">Proposal</th>
              </tr>
            </thead>
            <tbody>
              {open.map((p) => (
                <tr key={p.name}>
                  <td>
                    <Text value={groupLabel(p.type.group)} />
                  </td>
                  <td>
                    <Text value={p.type.resource} />
                  </td>
                  <td>
                    {p.sessionId ? (
                      <AppLink to={routes.session(p.sessionId)}>
                        <Text value={p.sessionId} />
                      </AppLink>
                    ) : (
                      <span className="muted">none recorded</span>
                    )}
                  </td>
                  <td>
                    <AppLink to={routes.proposal(p.name)}>
                      Review <Text value={p.name} />
                    </AppLink>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : null}
      </section>

      <section aria-label="The role">
        <h2>The role</h2>
        {needsAccess ? (
          <p role="note">
            <strong>{NEEDS_READ_ACCESS}.</strong> The rules can’t be shown.
          </p>
        ) : null}
        {liveRole ? (
          <>
            <p className="muted">
              ClusterRole kaddie-agent-read, resource version <Text value={liveRole.metadata.resourceVersion ?? 'unknown'} />.
            </p>
            {liveRole.aggregationRule ? <p role="note">The role has an aggregationRule, which the read-role rule forbids.</p> : null}
            <RulesTable rules={liveRole.rules ?? []} />
            <h3>As YAML</h3>
            <div className="request-body" role="region" aria-label="Role YAML" tabIndex={0}>
              <Text value={roleToYaml(liveRole)} block />
            </div>
          </>
        ) : null}
      </section>

      {mode === 'cluster' ? (
        liveRole ? (
          <RoleEditor role={liveRole} onApplied={roleLoad.reload} />
        ) : (
          <section aria-label="Role editor">
            <h2>Edit the role</h2>
            <p role="note">The editor starts from the live role, so it needs read access to kaddie-agent-read.</p>
          </section>
        )
      ) : null}
      {mode === 'git' ? (
        <section aria-label="Role changes">
          <h2>Changing the role</h2>
          <p>
            There is no editor in git mode. The role is changed by merging a pull request to the read-role file in the repository, under that
            repository’s review rules. A read proposal an operator approves opens that pull request.
          </p>
        </section>
      ) : null}
    </div>
  );
}
