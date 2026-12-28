/* One trigger: its line, and when it is open its spec, its mode and what can be done with it. */
import type { TriggerItem } from '../api/k8s';
import { ObjectRef } from '../components/ObjectRef';
import { Text } from '../components/Text';
import { subjectOf } from '../feed/feed';
import { useData } from '../services';
import { Btn, Failure, Spin } from '../sessions/parts';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import { plural } from '../ui/words';
import { Refused, type Write } from './parts';
import { triggerOf, type Trigger } from './trigger';

export interface TriggerRowProps {
  item: TriggerItem;
  open: boolean;
  /** The delete of this trigger waits for its confirmation. */
  confirming: boolean;
  denied: boolean;
  /** The mode or delete write under way from this row. */
  write: Write;
  /** The mode being written, while `write` is busy. */
  writing: 'Shadow' | 'Active' | null;
  onToggle: () => void;
  onMode: (mode: 'Shadow' | 'Active') => void;
  onAsk: (text: string) => void;
  onConfirm: (confirming: boolean) => void;
  onDelete: () => void;
}

export function TriggerRow({ item, open, confirming, denied, write, writing, onToggle, onMode, onAsk, onConfirm, onDelete }: TriggerRowProps) {
  const t = triggerOf(item);
  const bad = !!t.invalid;
  return (
    <li>
      <button type="button" className="trow" data-do={`trig:${t.name}`} aria-expanded={open} onClick={onToggle}>
        <span className={`mode ${bad ? 'bad' : t.mode.toLowerCase()}`}>{bad ? 'Not valid' : t.mode}</span>
        <span className="it">
          <b>
            <code>
              <Text value={t.name} />
            </code>
          </b>
          <span className="goal">
            <Text value={t.goal} />
          </span>
          <span className="meta">
            <span>{t.cron ? 'Runs on a schedule' : t.path ? 'Waits for a webhook' : `Watches ${t.watches}`}</span>
            <span>{t.today ? `${t.mode === 'Shadow' ? 'Would have fired' : 'Fired'} ${plural(t.today, 'time')} today` : 'Hasn’t fired today'}</span>
            {t.firing > 0 && <span>{t.firing} firing now</span>}
          </span>
        </span>
        <Icon name="down" className="chev" />
      </button>
      {open && (
        <div className="tbody">
          {t.invalid && (
            <p className="err" id={`trigwhy-${t.name}`}>
              <Icon name="bad" />
              <span>
                It can’t run until this is fixed:{' '}
                <code>
                  <Text value={t.invalid.message ?? ''} />
                </code>
              </span>
            </p>
          )}
          <Spec t={t} />
          <div className="pickmode">
            <div className="seg" role="group" aria-label={`Mode of ${t.name}`}>
              {(['Shadow', 'Active'] as const).map((mode) => {
                /* A trigger that is not valid cannot be made Active (it could never fire). The line above already
                   says why, so the button points at it and no words are added. Setting one that is Active back to
                   Shadow stays possible. */
                const refused = bad && mode === 'Active' && t.mode !== 'Active';
                return (
                  <button
                    key={mode}
                    type="button"
                    data-do={`trigmode:${t.name}:${mode}`}
                    aria-pressed={t.mode === mode}
                    disabled={denied || write.busy || refused}
                    aria-describedby={refused ? `trigwhy-${t.name}` : undefined}
                    aria-busy={writing === mode || undefined}
                    onClick={() => t.mode !== mode && onMode(mode)}
                  >
                    {writing === mode && <Spin />}
                    {mode}
                  </button>
                );
              })}
            </div>
            <p className="soft">
              {t.mode === 'Shadow'
                ? 'Shadow: records that this trigger fired without starting an agent session'
                : t.resumes
                  ? 'Active: the agent session is resumed when this trigger fires'
                  : 'Active: a new agent session is started when this trigger fires'}
            </p>
          </div>
          <Refused error={write.error} />
          {t.own ? (
            <p className="soft">Kaddie installs this trigger itself, so it can’t be deleted here.</p>
          ) : confirming ? (
            <div className="confirm">
              <p>
                <b>
                  Delete <Text value={t.name} />?
                </b>{' '}
                It stops watching at once. Sessions it already started are kept.
              </p>
              <div className="acts">
                <Btn act={`trigdelyes:${t.name}`} pri busy={write.busy} onClick={onDelete}>
                  Delete trigger
                </Btn>
                <Btn act="trigdel:" disabled={write.busy} onClick={() => onConfirm(false)}>
                  Cancel
                </Btn>
              </div>
            </div>
          ) : (
            <div className="acts">
              <Btn act={`trigask:${t.name}`} pri={bad} onClick={() => onAsk(`${bad ? 'Fix' : 'Change'} the trigger ${t.name}: `)}>
                {bad ? 'Fix with Kaddie' : 'Change with Kaddie'}
              </Btn>
              <Btn act={`trigdel:${t.name}`} disabled={denied || write.busy} onClick={() => onConfirm(true)}>
                Delete
              </Btn>
            </div>
          )}
        </div>
      )}
    </li>
  );
}

function Spec({ t }: { t: Trigger }) {
  return (
    <dl className="kv">
      {t.cron ? (
        <>
          <dt>Schedule</dt>
          <dd>
            <code>
              <Text value={t.cron} />
            </code>{' '}
            in <Text value={t.zone} />
          </dd>
        </>
      ) : (
        <>
          {t.path && (
            <>
              <dt>Webhook path</dt>
              <dd>
                <code>
                  <Text value={`/webhooks/${t.path}`} />
                </code>
              </dd>
            </>
          )}
          <dt>Fires when</dt>
          <dd>
            <code>
              <Text value={t.when} />
            </code>
          </dd>
          {t.hold && (
            <>
              <dt>For at least</dt>
              <dd>
                <Text value={t.hold} />
              </dd>
            </>
          )}
        </>
      )}
      {t.cooldown && (
        <>
          <dt>Quiet time</dt>
          <dd>
            <Text value={t.cooldown} /> for the same object after it fires
          </dd>
        </>
      )}
      {t.resumes && (
        <>
          <dt>Starts</dt>
          <dd>No new session. It brings back the session that drafted the change.</dd>
        </>
      )}
      {t.held.length > 0 && (
        <>
          <dt>Held back today</dt>
          <dd>
            <Text value={t.held.map((h) => `${plural(h.times, 'time')}: ${h.reason}`).join('. ')} />
          </dd>
        </>
      )}
      {t.firing > 0 && <FiringNow name={t.name} mode={t.mode} />}
    </dl>
  );
}

/** Read only while the trigger is open. */
function FiringNow({ name, mode }: { name: string; mode: Trigger['mode'] }) {
  const data = useData();
  const instances = useResource(data.triggerInstances(name));
  const kinds = useResource(data.kinds);
  const known = instances.value !== undefined && (kinds.value !== undefined || !!kinds.error);
  const firing = instances.value?.filter((n) => n.currentlyFiring && n.mode === mode) ?? [];
  if (known && !firing.length) return null;
  return (
    <>
      <dt>Firing now on</dt>
      <dd>
        {instances.value === undefined && instances.error ? (
          <Failure error={instances.error} what="what it matches" retry={() => void instances.refresh()} />
        ) : !known ? (
          <span className="holdval" aria-hidden="true" />
        ) : (
          firing.map((n) => {
            const object = subjectOf(n, kinds.value ?? (() => undefined));
            return (
              <span key={n.id}>
                {object ? (
                  <ObjectRef {...object} />
                ) : (
                  <code>
                    <Text value={typeof n.subject === 'string' ? n.subject : name} />
                  </code>
                )}{' '}
              </span>
            );
          })
        )}
      </dd>
    </>
  );
}
