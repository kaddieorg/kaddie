import { useState } from 'react';
import { useNavigate } from 'react-router-dom';

import { Text } from '../components/Text/Text';
import { routes } from '../routes';
import { useData } from '../services';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import { ChangeBlockItem, type BlockActions, type Focus } from './ChangeBlockItem';
import { headline } from './changeWords';
import { outcomeLine, SUMMARIZED, type Entry } from './conversation';
import { MarkdownText } from './MarkdownText';
import { ObjectName, Spin, When } from './parts';
import { PullRequest } from './PullRequest';
import { dueOf, momentOf, stamp } from './time';
import { resultHead, toolBadge, type ToolCall } from './toolCalls';
import { useReadType } from './useReadType';

export function TriggerName({ name }: { name: string }) {
  const navigate = useNavigate();
  return (
    <button type="button" className="obj" data-do={`opentrig:${name}`} aria-label={`Open the trigger ${name}`} onClick={() => navigate(routes.settings('triggers'))}>
      <Text value={name} />
    </button>
  );
}

/** Which tool calls and groups the person has opened or closed. */
export interface Opened {
  get: (key: string) => boolean | undefined;
  toggle: (key: string, open: boolean) => void;
}

export function useOpened(): Opened {
  const [map, setMap] = useState<ReadonlyMap<string, boolean>>(() => new Map());
  return { get: (key) => map.get(key), toggle: (key, open) => setMap((was) => new Map(was).set(key, open)) };
}

function Call({ sid, call, opened }: { sid: string; call: ToolCall; opened: Opened }) {
  const key = `${sid}:${call.id}`;
  const open = opened.get(key) ?? false;
  const r = call.result;
  return (
    <li className={r.state === 'running' ? 'run' : r.state === 'ok' ? '' : 'bad'}>
      <button type="button" className="trc" data-do={`fold:${key}`} aria-expanded={open} onClick={() => opened.toggle(key, !open)}>
        {r.state === 'running' ? <Spin /> : <Icon name={r.state === 'ok' ? 'check' : 'bad'} />}
        <span>
          <Text value={call.label} />
        </span>
        <small>{toolBadge(r)}</small>
      </button>
      {open && (
        <div className="tdet">
          <p>
            <span>Tool</span>{' '}
            <code>
              <Text value={call.name} />
            </code>
          </p>
          <pre tabIndex={0}>
            <Text value={call.args} />
          </pre>
          {r.state === 'running' ? (
            <p className="soft">No result yet.</p>
          ) : (
            <>
              <p>
                <span>Result</span> {resultHead(r)}
              </p>
              <pre tabIndex={0} className={r.state === 'ok' ? undefined : 'err'}>
                <Text value={r.output || '(empty)'} />
              </pre>
              {r.cut && <p className="soft">{r.cut}</p>}
            </>
          )}
        </div>
      )}
    </li>
  );
}

function Work({ sid, entry, opened }: { sid: string; entry: Extract<Entry, { kind: 'work' }>; opened: Opened }) {
  const key = `${sid}:${entry.calls[0].id}:all`;
  const open = opened.get(key) ?? entry.live;
  return (
    <li className="work">
      <button type="button" className="wtog" data-do={`fold:${key}`} aria-expanded={open} onClick={() => opened.toggle(key, !open)}>
        <Icon name="down" className="chev" />
        <span>{entry.label}</span>
      </button>
      {open && (
        <ol className="did">
          {entry.calls.map((c) => (
            <Call key={c.id} sid={sid} call={c} opened={opened} />
          ))}
        </ol>
      )}
    </li>
  );
}

function Outcome({ entry }: { entry: Extract<Entry, { kind: 'outcome' }> }) {
  const data = useData();
  const { view } = useReadType(useResource(data.proposal(entry.proposal)).value);
  const kinds = useResource(data.kinds).value;
  const line = outcomeLine(entry, view ? headline(view, kinds ?? (() => undefined)) : null);
  const at = momentOf(entry.ts, Date.now());
  return (
    <li className="evt">
      <Icon name={entry.icon} />
      <span>
        {line.lead}
        {line.change.code ? (
          <code>
            <Text value={line.change.text} />
          </code>
        ) : (
          <Text value={line.change.text} />
        )}
        {line.tail}
      </span>
      {at && <When at={at} />}
    </li>
  );
}

export interface EntryContext {
  sid: string;
  opened: Opened;
  actions: BlockActions;
  focus: Focus | null;
}

export function EntryItem({ entry, sid, opened, actions, focus }: EntryContext & { entry: Entry }) {
  switch (entry.kind) {
    case 'message':
      return (
        <li className={entry.mine ? 'you' : 'you other'} title={stamp(Date.parse(entry.ts))}>
          {!entry.mine && (
            <small>
              <Text value={entry.sender} />
            </small>
          )}
          <p>
            <Text value={entry.text} />
          </p>
        </li>
      );
    case 'trigger': {
      const at = momentOf(entry.ts, Date.now());
      return (
        <li className="evt">
          <Icon name="bolt" />
          <span>
            The trigger <TriggerName name={entry.trigger} />
            {entry.object ? (
              <>
                {' '}
                matched <Text value={entry.object.kind} /> <ObjectName object={entry.object} />
              </>
            ) : (
              ' fired'
            )}
          </span>
          {at && <When at={at} />}
          {entry.goal && (
            <p>
              <Text value={entry.goal} />
            </p>
          )}
        </li>
      );
    }
    case 'outcome':
      return <Outcome entry={entry} />;
    case 'kaddie':
      return (
        <li className="kaddie">
          <MarkdownText source={entry.text} />
        </li>
      );
    case 'work':
      return <Work sid={sid} entry={entry} opened={opened} />;
    case 'change':
      return <ChangeBlockItem name={entry.name} drafted={entry.uid} actions={actions} focus={focus} />;
    case 'pr':
      return <PullRequest name={entry.name} actions={actions} />;
    case 'summarized':
      return (
        <li className="evt">
          <Icon name="minus" />
          <span>{SUMMARIZED}</span>
        </li>
      );
    case 'ended':
      return (
        <li className={`evt stop ${entry.outcome}`}>
          <Icon name={entry.outcome === 'Completed' ? 'clock' : 'bad'} />
          <span>
            <Text value={entry.text} />
          </span>
        </li>
      );
    case 'live':
      return (
        /* The status is on the words: a list may hold only list items, and a list item cannot be a status. */
        <li className="evt live">
          <Spin />
          <span role="status">{entry.text}</span>
          {entry.followUp && <p role="status">{entry.followUp}</p>}
        </li>
      );
    case 'waiting': {
      const at = dueOf(entry.until, Date.now());
      return (
        <li className="evt">
          <Icon name="clock" />
          <span role="status">Waiting.{at && <> The next check is due at <When at={at} />.</>}</span>
        </li>
      );
    }
  }
}
