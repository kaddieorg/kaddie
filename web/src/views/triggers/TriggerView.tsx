import { useCallback, useEffect, useRef, useState } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { stringify } from 'yaml';

import { ApiError } from '../../api/errors';
import type { TriggerItem } from '../../api/k8s';
import type { SessionSummary } from '../../api/types';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { useSreMode } from '../../components/ModeBanner';
import { PermissionGate } from '../../components/PermissionGate';
import { Text } from '../../components/Text';
import { formatInt, formatTime } from '../../format';
import { routes } from '../../routes';
import { useServices } from '../../services';
import { InstancesSection } from './Instances';
import { PromoteDialog, ReturnDialog } from './ModeDialogs';
import { firingCount, modeOf, promoteVerdict, sourceDetail, sourceOf, suppressionText, triggerPermission, UNREADABLE, validityOf } from './model';
import { TriggerEditor } from './TriggerEditor';

type Loaded = { status: 'loading' } | { status: 'ready'; trigger: TriggerItem } | { status: 'error'; error: ApiError };

const TABS = ['spec', 'instances', 'sessions'] as const;
type Tab = (typeof TABS)[number];
const TAB_LABELS: Record<Tab, string> = { spec: 'Definition', instances: 'Instances', sessions: 'Sessions' };

const WATCH_POLL_MS = 3000;
const WATCH_POLLS = 10;

function useTrigger(name: string) {
  const { k8s } = useServices();
  const [state, setState] = useState<Loaded>({ status: 'loading' });
  const [epoch, setEpoch] = useState(0);
  const polls = useRef(0);

  useEffect(() => {
    setState({ status: 'loading' });
  }, [name]);

  useEffect(() => {
    const ctl = new AbortController();
    k8s.getTrigger(name, ctl.signal).then(
      (trigger) => !ctl.signal.aborted && setState({ status: 'ready', trigger }),
      (e: unknown) => !ctl.signal.aborted && setState({ status: 'error', error: e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed') }),
    );
    return () => ctl.abort();
  }, [k8s, name, epoch]);

  const reload = useCallback(() => setEpoch((n) => n + 1), []);
  /** After an apply, keep re-reading for a while so the Valid condition shows up without a refresh. */
  const watch = useCallback(() => {
    polls.current = WATCH_POLLS;
    setEpoch((n) => n + 1);
  }, []);
  useEffect(() => {
    if (polls.current <= 0) return;
    const t = setTimeout(() => {
      polls.current -= 1;
      setEpoch((n) => n + 1);
    }, WATCH_POLL_MS);
    return () => clearTimeout(t);
  }, [epoch]);
  return { state, reload, watch };
}

function Field({ label, value }: { label: string; value: string | undefined }) {
  if (value === undefined || value === '') return null;
  return (
    <>
      <dt>{label}</dt>
      <dd>
        <Text value={value} />
      </dd>
    </>
  );
}

function SpecFields({ trigger }: { trigger: TriggerItem }) {
  const spec = trigger.spec ?? {};
  const w = spec.watch;
  const s = spec.schedule;
  const h = spec.webhook;
  return (
    <dl className="config-fields">
      <dt>Source</dt>
      <dd>{sourceOf(trigger)}</dd>
      {w ? (
        <>
          <Field label="Watches" value={`${w.apiVersion ?? ''} ${w.resource ?? ''}`.trim()} />
          <Field label="Namespaces" value={w.namespaceSelector ? JSON.stringify(w.namespaceSelector) : 'all the agent can read'} />
          <Field label="When" value={w.when} />
          <Field label="For" value={w.for} />
          <Field label="Subject" value={w.subject} />
        </>
      ) : null}
      {s ? (
        <>
          <Field label="Cron" value={s.cron} />
          <Field label="Timezone" value={s.timezone ?? 'UTC'} />
        </>
      ) : null}
      {h ? (
        <>
          <Field label="Path" value={`/webhooks/${h.path ?? ''}`} />
          <Field label="Auth" value={`${h.auth?.type ?? ''} with Secret ${h.auth?.secretName ?? ''}`} />
          <Field label="When" value={h.when} />
          <Field label="Subject" value={h.subject} />
          <Field label="Expires after" value={h.expireAfter} />
        </>
      ) : null}
      <Field label="Goal" value={spec.session?.goal} />
      <Field label="Resume" value={spec.session?.resume ?? 'None'} />
      <Field label="Cooldown" value={spec.controls?.cooldown ?? 'none'} />
    </dl>
  );
}

function StatusSection({ trigger }: { trigger: TriggerItem }) {
  const v = validityOf(trigger);
  const st = trigger.status;
  return (
    <section aria-label="Status">
      <h2>Status</h2>
      {v.state === 'valid' ? <p role="status">Valid: kaddie-sessions compiled and can evaluate this trigger.</p> : null}
      {v.state === 'unknown' ? <p role="status">kaddie-sessions has not reported whether this trigger is valid yet.</p> : null}
      {v.state === 'invalid' ? (
        <div role="alert" className="notice notice-error">
          <p>
            <strong>Not valid{v.reason ? ` (${v.reason})` : ''}.</strong> {v.message ? <Text value={v.message} /> : null}
          </p>
          {v.reason === UNREADABLE ? (
            <p>
              The agent can’t read what this trigger watches. Extend its read role in the <AppLink to={routes.scope()}>read-scope manager</AppLink>, and the
              trigger becomes valid on the next resync without a restart.
            </p>
          ) : null}
        </div>
      ) : null}
      <dl className="config-fields">
        <dt>Last fired</dt>
        <dd>{st?.lastFired ? formatTime(st.lastFired) : <span className="muted">never</span>}</dd>
        <dt>Instances</dt>
        <dd>{formatInt(st?.instances ?? 0)}</dd>
        <dt>Firing now</dt>
        <dd>{formatInt(st?.firingInstances ?? 0)}</dd>
        <dt>Fired today</dt>
        <dd>{formatInt(st?.firedToday ?? 0)}</dd>
        <dt>Suppressed today</dt>
        <dd>
          <Text value={suppressionText(st?.suppressedToday)} />
        </dd>
      </dl>
    </section>
  );
}

function SessionsSection({ name }: { name: string }) {
  const { sessions } = useServices();
  const [state, setState] = useState<{ status: 'loading' } | { status: 'ready'; items: SessionSummary[] } | { status: 'error'; error: ApiError }>({ status: 'loading' });
  useEffect(() => {
    const ctl = new AbortController();
    sessions.list({ trigger: name }, undefined, ctl.signal).then(
      (r) => !ctl.signal.aborted && setState({ status: 'ready', items: r.sessions }),
      (e: unknown) => !ctl.signal.aborted && setState({ status: 'error', error: e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed') }),
    );
    return () => ctl.abort();
  }, [sessions, name]);
  return (
    <section aria-label="Sessions">
      <h2>Sessions</h2>
      <p>
        <AppLink to={routes.sessions({ trigger: name })}>All sessions this trigger started</AppLink>
      </p>
      {state.status === 'loading' ? <p aria-busy="true">Reading sessions…</p> : null}
      {state.status === 'error' ? <ErrorNotice error={state.error} doing="list this trigger’s sessions" /> : null}
      {state.status === 'ready' && state.items.length === 0 ? <p className="muted">This trigger has started no session. A Shadow trigger never does.</p> : null}
      {state.status === 'ready' && state.items.length > 0 ? (
        <table className="result-table">
          <caption className="visually-hidden">Sessions started by the trigger</caption>
          <thead>
            <tr>
              <th scope="col">Session</th>
              <th scope="col">Fire</th>
              <th scope="col">Last activity</th>
            </tr>
          </thead>
          <tbody>
            {state.items.map((s) => (
              <tr key={s.id}>
                <th scope="row">
                  <AppLink to={routes.session(s.id)}>
                    <Text value={s.title || s.id} />
                  </AppLink>
                </th>
                <td>{s.fire ?? ''}</td>
                <td>{formatTime(s.lastActivityAt)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : null}
    </section>
  );
}

export function TriggerView() {
  const { name = '' } = useParams();
  const [params] = useSearchParams();
  const tab: Tab = TABS.find((t) => t === params.get('tab')) ?? 'spec';
  const { state, reload, watch } = useTrigger(name);
  const mode = useSreMode();
  const [dialog, setDialog] = useState<'promote' | 'return' | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    document.title = `Trigger ${name} · Kaddie`;
  }, [name]);

  const trigger = state.status === 'ready' ? state.trigger : null;
  const current = trigger ? modeOf(trigger) : 'Shadow';
  const paused = mode.state.status === 'ready' && mode.state.triggersPaused;

  const done = (what: string) => {
    setDialog(null);
    setNotice(what);
    watch();
  };

  return (
    <div className="view trigger-view">
      <h1>Trigger {name}</h1>
      <p>
        <AppLink to={routes.triggers()}>All triggers</AppLink>
      </p>
      {paused ? (
        <p role="note" className="notice">
          <strong>Triggers are paused.</strong> Nothing fires, in Shadow or Active, until they are resumed in System.
        </p>
      ) : null}
      {state.status === 'loading' ? <p aria-busy="true">Reading the trigger…</p> : null}
      {state.status === 'error' ? (
        state.error.status === 404 ? (
          <p role="note">
            There is no trigger named <Text value={name} />, or you can’t see it. <AppLink to={routes.triggers()}>Back to the triggers</AppLink>.
          </p>
        ) : (
          <ErrorNotice error={state.error} doing="read this trigger" onRetry={reload} />
        )
      ) : null}

      {trigger ? (
        <>
          <p>
            Mode: <strong>{current}</strong>. Source: {sourceOf(trigger)} <Text value={sourceDetail(trigger)} className="muted" />.
          </p>
          {notice ? (
            <p role="status" className="notice-ok">
              {notice}
            </p>
          ) : null}
          <div className="action">
            {current === 'Shadow' ? (
              <PermissionGate check={triggerPermission('patch', name)}>
                {(g) => (
                  <button type="button" className="primary" disabled={g.disabled} aria-describedby={g.describedBy} onClick={() => setDialog('promote')}>
                    Promote to Active
                  </button>
                )}
              </PermissionGate>
            ) : (
              <PermissionGate check={triggerPermission('patch', name)}>
                {(g) => (
                  <button type="button" disabled={g.disabled} aria-describedby={g.describedBy} onClick={() => setDialog('return')}>
                    Return to Shadow
                  </button>
                )}
              </PermissionGate>
            )}
          </div>
          {current === 'Shadow' && !promoteVerdict(trigger).ok ? (
            <p role="note" className="muted">
              Can’t be promoted yet: <Text value={(promoteVerdict(trigger) as { reason: string }).reason} />
            </p>
          ) : null}

          <nav aria-label="Trigger sections" className="tabs">
            {TABS.map((t) => (
              <AppLink key={t} to={routes.trigger(name, t === 'spec' ? undefined : t)} className={t === tab ? 'tab tab-current' : 'tab'}>
                {TAB_LABELS[t]}
              </AppLink>
            ))}
          </nav>

          {tab === 'spec' ? (
            <>
              <StatusSection trigger={trigger} />
              <section aria-label="Spec">
                <h2>Spec</h2>
                <SpecFields trigger={trigger} />
                <h3>As YAML</h3>
                <div className="request-body" role="region" aria-label="Spec YAML" tabIndex={0}>
                  <Text value={stringify(trigger.spec ?? {})} block />
                </div>
              </section>
              <TriggerEditor trigger={trigger} onSaved={watch} />
            </>
          ) : null}
          {tab === 'instances' ? <InstancesSection trigger={name} mode={current} /> : null}
          {tab === 'sessions' ? <SessionsSection name={name} /> : null}

          {dialog === 'promote' ? (
            <PromoteDialog trigger={trigger} firing={firingCount(trigger)} onCancel={() => setDialog(null)} onDone={() => done(`${name} is Active. Its sessions appear under Sessions.`)} />
          ) : null}
          {dialog === 'return' ? (
            <ReturnDialog trigger={trigger} onCancel={() => setDialog(null)} onDone={() => done(`${name} is back in Shadow.`)} />
          ) : null}
        </>
      ) : null}
    </div>
  );
}
