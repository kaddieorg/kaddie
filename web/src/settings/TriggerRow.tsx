/* One trigger: its line, and when it is open its spec, its mode and what Kaddie can be asked to do with it. */
import { useId } from 'react';

import type { TriggerItem } from '../api/k8s';
import { ObjectRef } from '../components/ObjectRef';
import { Text } from '../components/Text';
import { markWords } from '../data/ownership';
import { useFeedActions } from '../feed/actions';
import { subjectOf } from '../feed/feed';
import { useData } from '../services';
import { Failure } from '../sessions/parts';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import type { IconName } from '../ui/icons';
import { plural } from '../ui/words';
import { stopOf, WhyOff } from './parts';
import { deleteAsk, editAsk, modeAsk, triggerOf, type Trigger } from './trigger';

export interface TriggerRowProps {
  item: TriggerItem;
  open: boolean;
  /** Opens the trigger of this name in place of the one that is open. '' closes it. */
  onOpen: (name: string) => void;
}

export function TriggerRow({ item, open, onOpen }: TriggerRowProps) {
  const t = triggerOf(item);
  const bad = !!t.invalid;
  return (
    <li>
      <button type="button" className="trow" data-do={`trig:${t.name}`} aria-expanded={open} onClick={() => onOpen(open ? '' : t.name)}>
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
      {open && <Body t={t} />}
    </li>
  );
}

function Body({ t }: { t: Trigger }) {
  const stop = stopOf(useResource(useData().runState).value);
  const id = useId();
  const [invalid, off] = [`${id}invalid`, `${id}off`];
  const why = stop ? off : undefined;
  return (
    <div className="tbody">
      {t.invalid && (
        <p className="err" id={invalid}>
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
      <p className="soft">
        {t.mode === 'Shadow'
          ? 'Shadow: records that this trigger fired without starting an agent session'
          : t.resumes
            ? 'Active: the agent session is resumed when this trigger fires'
            : 'Active: a new agent session is started when this trigger fires'}
      </p>
      {t.mark && (
        <p className="soft">
          <Text value={`Deployed from git by ${markWords(t.mark)}.`} /> A change to it is a pull request, which Kaddie drafts.
        </p>
      )}
      <WhyOff cant="change this trigger" paused id={off} />
      <div className="acts">
        <Ask act={`trigask:${t.name}`} message={editAsk(t)} icon="edit" look={t.invalid ? 'pri' : ''} off={!!stop} why={why}>
          {t.invalid ? 'Fix trigger' : 'Edit trigger'}
        </Ask>
        {t.mode === 'Shadow' ? (
          /* A trigger that is not valid could never fire, so it can't be made Active. The line above says why. */
          <Ask act={`trigmodeask:${t.name}:Active`} message={modeAsk(t)} icon="bolt" look="t-ok" off={!!stop || !!t.invalid} why={why ?? (t.invalid ? invalid : undefined)}>
            Make active
          </Ask>
        ) : (
          <Ask act={`trigmodeask:${t.name}:Shadow`} message={modeAsk(t)} icon="eye" look="t-info" off={!!stop} why={why}>
            Move to shadow mode
          </Ask>
        )}
        {!t.own && (
          <Ask act={`trigdelask:${t.name}`} message={deleteAsk(t)} icon="trash" look="t-bad" off={!!stop} why={why}>
            Delete trigger
          </Ask>
        )}
      </div>
      {t.own && <p className="soft">Kaddie installs this trigger itself, so it can’t be deleted here.</p>}
    </div>
  );
}

interface AskProps {
  act: string;
  /** Written into a new conversation, for the person to send. */
  message: string;
  icon: IconName;
  look: '' | 'pri' | 't-ok' | 't-info' | 't-bad';
  off: boolean;
  /** The id of the line that says why the button is off. */
  why: string | undefined;
  children: string;
}

function Ask({ act, message, icon, look, off, why, children }: AskProps) {
  const { compose } = useFeedActions();
  return (
    <button type="button" className={look ? `btn ${look}` : 'btn'} data-do={act} disabled={off} aria-describedby={why} onClick={() => compose(message)}>
      <Icon name={icon} />
      {children}
    </button>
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
