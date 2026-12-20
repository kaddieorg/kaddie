import { useEffect, useId, useState } from 'react';

import { ApiError } from '../../api/errors';
import type { TriggerItem } from '../../api/k8s';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { PermissionGate } from '../../components/PermissionGate';
import { Text } from '../../components/Text';
import { routes } from '../../routes';
import { useK8sApi } from '../../services';
import {
  diffTrigger,
  EXAMPLES,
  parseTrigger,
  SOURCE_NOTES,
  SOURCES,
  specModeOf,
  triggerPermission,
  triggerToYaml,
  type SpecChange,
  type TriggerSource,
} from './model';

interface Checked {
  text: string;
  submitted: Record<string, unknown>;
  name: string;
  changes: SpecChange[];
  /** Set when the edit would make the trigger Active, which only the promote dialog may do. */
  refusal: string | null;
}

const json = (v: unknown): string => JSON.stringify(v) ?? '';
const asApiError = (e: unknown, what: string): ApiError => (e instanceof ApiError ? e : new ApiError(0, 'Unknown', `${what} failed`));

export const PROMOTE_ONLY_IN_DIALOG =
  'This would make the trigger Active. Only the Promote dialog does that, because promoting starts a session for every condition that holds now. Save it as Shadow, then promote it.';

export function SpecDiff({ changes }: { changes: SpecChange[] }) {
  if (changes.length === 0) return <p className="muted">The dry run changes no field.</p>;
  return (
    <table className="diff-table">
      <caption className="visually-hidden">Fields this request changes</caption>
      <thead>
        <tr>
          <th scope="col">Field</th>
          <th scope="col">Before</th>
          <th scope="col">After</th>
          <th scope="col">Set by</th>
        </tr>
      </thead>
      <tbody>
        {changes.map((c) => (
          <tr key={c.path}>
            <th scope="row">
              <Text value={c.path} />
            </th>
            <td>{c.before === undefined ? <span className="muted">(added)</span> : <Text value={json(c.before)} />}</td>
            <td>{c.after === undefined ? <span className="muted">(removed)</span> : <Text value={json(c.after)} />}</td>
            <td>{c.byServer ? 'The API server (a default or admission)' : 'Your edit'}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

export type TriggerEditorProps = { onSaved: () => void } & ({ create: true } | { create?: false; trigger: TriggerItem });

export function TriggerEditor(props: TriggerEditorProps) {
  const k8s = useK8sApi();
  const live = props.create ? null : props.trigger;
  const version = live?.metadata.resourceVersion ?? '';
  const [source, setSource] = useState<TriggerSource>('watch');
  const [text, setText] = useState(() => (live ? triggerToYaml(live) : EXAMPLES.watch));
  const [seededFor, setSeededFor] = useState(version);
  const [problem, setProblem] = useState<string | null>(null);
  const [checked, setChecked] = useState<Checked | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const [notice, setNotice] = useState<{ text: string; name?: string } | null>(null);
  const areaId = useId();
  const helpId = useId();
  const sourceId = useId();

  useEffect(() => {
    if (!live || version === seededFor) return;
    setText(triggerToYaml(live));
    setSeededFor(version);
    setChecked(null);
    setProblem(null);
  }, [live, version, seededFor]);

  const reset = () => {
    setChecked(null);
    setNotice(null);
    setError(null);
  };

  const pickSource = (s: TriggerSource) => {
    setSource(s);
    setText(EXAMPLES[s]);
    setProblem(null);
    reset();
  };

  const dryRun = async () => {
    reset();
    const parsed = parseTrigger(text);
    if (!parsed.ok) {
      setProblem(parsed.error);
      return;
    }
    const meta = parsed.trigger.metadata as { name?: unknown } | undefined;
    const name = typeof meta?.name === 'string' ? meta.name : '';
    if (name === '') {
      setProblem('The trigger needs metadata.name.');
      return;
    }
    if (live && name !== live.metadata.name) {
      setProblem(`This editor edits ${live.metadata.name}. To make another trigger, create one.`);
      return;
    }
    setProblem(null);
    setBusy(true);
    try {
      const result = live ? await k8s.putTrigger(name, parsed.trigger, { dryRun: true }) : await k8s.createTrigger(parsed.trigger, { dryRun: true });
      const after = specModeOf(result as unknown as Record<string, unknown>);
      const becomesActive = (after ?? 'Shadow') === 'Active' && (live === null || (live.spec?.mode ?? 'Shadow') !== 'Active');
      setChecked({
        text,
        submitted: parsed.trigger,
        name,
        changes: diffTrigger(live, parsed.trigger, result),
        refusal: becomesActive ? PROMOTE_ONLY_IN_DIALOG : null,
      });
    } catch (e) {
      setError(asApiError(e, 'the dry run'));
    } finally {
      setBusy(false);
    }
  };

  const fresh = checked !== null && checked.text === text;
  const canApply = fresh && checked.changes.length > 0 && checked.refusal === null;

  const apply = async () => {
    if (!fresh || !canApply) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      if (live) await k8s.putTrigger(checked.name, checked.submitted);
      else await k8s.createTrigger(checked.submitted);
      setChecked(null);
      setNotice({ text: live ? 'The trigger was applied. Its Valid condition appears below when kaddie-sessions has evaluated it.' : 'The trigger was created in the mode you set.', name: checked.name });
      props.onSaved();
    } catch (e) {
      const err = asApiError(e, 'applying the trigger');
      if (err.status === 409 && live) {
        setChecked(null);
        setNotice({ text: 'The trigger changed since you loaded it, so nothing was applied. It was reloaded: check your edit against the new object and dry run again.' });
        props.onSaved();
      } else {
        setError(err);
      }
    } finally {
      setBusy(false);
    }
  };

  const gate = live ? triggerPermission('update', live.metadata.name) : triggerPermission('create');

  return (
    <section aria-label={live ? 'Trigger editor' : 'Create a trigger'}>
      <h2>{live ? 'Edit the trigger' : 'Create a trigger'}</h2>
      <p id={helpId} className="muted">
        {live
          ? 'Edit the whole SRETrigger. Dry run asks the API server as you, then shows what would change. Apply sends it with the resource version you loaded. CEL is not evaluated here: after you apply, kaddie-sessions compiles it and reports the Valid condition on this page.'
          : 'Start from an example for the kind of source you want, change it, and dry run it. CEL is not evaluated here: after you create it, kaddie-sessions compiles it and reports the Valid condition.'}{' '}
        A trigger with no <code>spec.mode</code> is <strong>Shadow</strong>: it records its fires and starts nothing. The daily budget ceiling
        (<code>sessions.queue.triggered.maxRunsPerDay</code>, <code>sessions.triggers.maxInstancesPerTrigger</code>) are set in the chart and no trigger can
        raise them; <code>controls.cooldown</code> is the one control a trigger has.
      </p>
      {!live ? (
        <div className="field">
          <label htmlFor={sourceId}>Example for a source</label>
          <select id={sourceId} value={source} onChange={(e) => pickSource(e.target.value as TriggerSource)}>
            {SOURCES.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
          <p className="muted">{SOURCE_NOTES[source]}</p>
        </div>
      ) : null}
      <div className="field">
        <label htmlFor={areaId}>Trigger (YAML)</label>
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
          }}
        />
      </div>
      {problem ? (
        <p role="alert" className="field-error">
          <Text value={problem} />
        </p>
      ) : null}
      {error ? <ErrorNotice error={error} doing="check or apply the trigger" /> : null}
      {notice ? (
        <p role="status" className="notice-ok">
          {notice.text}
          {notice.name ? (
            <>
              {' '}
              <AppLink to={routes.trigger(notice.name)}>
                Open <Text value={notice.name} />
              </AppLink>
            </>
          ) : null}
        </p>
      ) : null}

      {fresh ? (
        <div aria-label="Dry run result" role="region">
          <h3>Dry run</h3>
          <p role="status">The API server accepts this trigger.</p>
          <SpecDiff changes={checked.changes} />
          {checked.refusal ? (
            <p role="alert" className="field-error">
              {checked.refusal}
            </p>
          ) : null}
        </div>
      ) : null}

      <div className="action">
        <PermissionGate check={gate}>
          {(g) => (
            <>
              <button type="button" disabled={g.disabled || busy} aria-describedby={g.describedBy} onClick={() => void dryRun()}>
                Dry run
              </button>{' '}
              <button type="button" className="primary" disabled={g.disabled || busy || !canApply} aria-describedby={g.describedBy} onClick={() => void apply()}>
                {live ? 'Apply trigger' : 'Create trigger'}
              </button>
            </>
          )}
        </PermissionGate>
      </div>
    </section>
  );
}
