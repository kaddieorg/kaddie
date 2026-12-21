import { useCallback, useEffect, useMemo } from 'react';
import { useParams } from 'react-router-dom';

import { policyApi, type BuiltinProtection, type Builtins } from '../../api/policy';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { arr, obj, str, strs } from '../../components/records/decode';
import { Text } from '../../components/Text';
import { routes } from '../../routes';
import { useServices } from '../../services';
import { useLoad } from '../system/useLoad';

export const anchorOf = (id: string): string => `protection-${id}`;

function Protection({ p, target }: { p: BuiltinProtection; target: boolean }) {
  return (
    <section id={anchorOf(p.id)} className={target ? 'protection protection-target' : 'protection'} aria-label={p.id} {...(target ? { 'aria-current': 'location' as const } : {})}>
      <h3>
        <code>{p.id}</code> <span className="badge">not removable</span>
      </h3>
      <p>
        <strong>Matches:</strong> <Text value={p.summary} />
      </p>
      <p>
        <strong>Why:</strong> <Text value={p.explanation} />
      </p>
    </section>
  );
}

function Repositories({ repositories }: { repositories: unknown[] }) {
  return (
    <section aria-labelledby="policy-repositories">
      <h2 id="policy-repositories">GitOps repositories</h2>
      <table className="result-table">
        <caption className="visually-hidden">Registered repositories</caption>
        <thead>
          <tr>
            <th scope="col">Repository</th>
            <th scope="col">Target branch</th>
            <th scope="col">Protected paths</th>
            <th scope="col">Deploy paths</th>
          </tr>
        </thead>
        <tbody>
          {repositories.map((r, i) => {
            const o = obj(r);
            return (
              <tr key={i}>
                <th scope="row">
                  <Text value={str(o.name)} />
                </th>
                <td>
                  <Text value={str(o.targetBranch) || str(o.branch)} />
                </td>
                <td>
                  <Text value={strs(o.protectedPaths).join(', ')} />
                </td>
                <td>
                  <Text value={strs(o.deployPaths).join(', ')} />
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </section>
  );
}

export function PolicyView() {
  const { protection } = useParams();
  const { api, k8s } = useServices();
  const policy = useMemo(() => policyApi(api), [api]);
  useEffect(() => {
    document.title = 'Policy viewer · Kaddie';
  }, []);

  const builtins = useLoad(useCallback((s: AbortSignal) => policy.builtins(s), [policy]));
  // Repositories exist only with GitOps on. A config the viewer can't read means no section, not an error.
  const config = useLoad(useCallback((s: AbortSignal) => k8s.getSreConfig(s).catch(() => null), [k8s]));
  const repositories = config.state.status === 'ready' ? arr(config.state.value?.spec?.repositories) : [];

  const ready: Builtins | null = builtins.state.status === 'ready' ? builtins.state.value : null;
  const known = ready ? ready.groups.some((g) => g.protections.some((p) => p.id === protection)) : false;
  useEffect(() => {
    if (!protection || !known) return;
    document.getElementById(anchorOf(protection))?.scrollIntoView?.({ block: 'start' });
  }, [protection, known]);

  return (
    <div className="view">
      <h1>Policy viewer</h1>
      <p>
        These built-in protections decide which proposals are flagged high risk. Kaddie ships them as code: there is no editor, and nothing in the
        cluster changes them. Further restrictions on what humans may apply belong in the cluster’s admission policies.
      </p>
      <p>
        <AppLink to={routes.policySimulate()}>Test a request in the policy simulator</AppLink>
      </p>
      {builtins.state.status === 'loading' ? <p role="status">Loading the protections…</p> : null}
      {builtins.state.status === 'error' ? <ErrorNotice error={builtins.state.error} doing="read the built-in protections" onRetry={builtins.reload} /> : null}
      {protection && ready && !known ? (
        <div className="notice notice-error" role="alert">
          <p>
            <strong>
              No such protection: <Text value={protection} />.
            </strong>{' '}
            The protections kaddie ships are listed below.
          </p>
        </div>
      ) : null}
      {ready ? (
        <>
          <p>
            Protections version <strong>{ready.version}</strong>.
          </p>
          {ready.groups.map((g) => (
            <section key={g.name} aria-label={g.name}>
              <h2>
                <Text value={g.name} />
              </h2>
              {g.protections.map((p) => (
                <Protection key={p.id} p={p} target={p.id === protection} />
              ))}
            </section>
          ))}
        </>
      ) : null}
      {repositories.length > 0 ? <Repositories repositories={repositories} /> : null}
    </div>
  );
}
