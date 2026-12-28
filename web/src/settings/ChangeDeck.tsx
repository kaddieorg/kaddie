/* The card at the top of a Settings page for a change that edits what the page is about: "Change to review" while
   it waits, "Applied, rolling out" while the pods it replaced are still starting. Two or more are one card with a
   pager. Its button opens the change in the drawer. */
import { useState } from 'react';

import type { ProposalView } from '../api/exec';
import { Text } from '../components/Text';
import { rolloutOf } from '../data';
import { useFeedActions } from '../feed/actions';
import type { SettingsPage } from '../routes';
import { useData } from '../services';
import { headline } from '../sessions/changeWords';
import { Failure } from '../sessions/parts';
import { justApplied } from '../sessions/rollout';
import { useResource, useResources } from '../state/resource';
import { Icon } from '../ui/Icon';
import { isAbout, newestFirst, requestsOf, waitingChanges } from './waiting';

export function ChangeDeck({ page }: { page: SettingsPage }) {
  const data = useData();
  const { showChange } = useFeedActions();
  const proposals = useResource(data.proposals);
  const config = useResource(data.config).value;
  const kinds = useResource(data.kinds);
  /* By name, so that a newer change arriving does not turn the card over under the reader. */
  const [shown, setShown] = useState('');

  const applied = (proposals.value ?? []).flatMap((view) => {
    const execution = view.proposal.status?.execution;
    const workload = isAbout(view, page) ? justApplied(execution?.phase, execution?.actedAt, requestsOf(view)) : null;
    return workload ? [{ view, workload }] : [];
  });
  const workloads = useResources(applied.map((a) => data.workload(a.workload)));

  if (proposals.value === undefined) {
    return proposals.error ? <Failure error={proposals.error} what="the changes" retry={() => void proposals.refresh()} /> : null;
  }
  if (config === undefined || (kinds.value === undefined && !kinds.error)) return null;
  const rolling = applied.filter((_, i) => rolloutOf(workloads[i]?.value)).map((a) => a.view);
  const open = waitingChanges(proposals.value, page, config.proposalExpirySeconds ?? 0, Date.now());
  const cards: ProposalView[] = [...open, ...rolling].sort(newestFirst);
  const at = Math.max(0, cards.findIndex((v) => v.proposal.metadata.name === shown));
  const change = cards[at];
  if (!change) return null;
  const { name } = change.proposal.metadata;
  const landing = rolling.includes(change);
  const many = cards.length > 1;
  const step = (by: number) => setShown(cards[(at + by + cards.length) % cards.length]!.proposal.metadata.name);

  return (
    <div className={many ? 'deck' : undefined} role={many ? 'group' : undefined} aria-label={many ? `${cards.length} changes to review` : undefined}>
      <div className={`prop ${landing ? 'landing' : 'waiting'}`}>
        <p className="tag">{landing ? 'Applied, rolling out' : 'Change to review'}</p>
        <b>
          <Text value={headline(change, kinds.value ?? (() => undefined))} />
        </b>
        {many && (
          <span className="pager">
            <button type="button" className="btn quiet small icon" data-do={`deck:${page}:prev`} aria-label="Previous change" onClick={() => step(-1)}>
              <Icon name="down" />
            </button>
            <span aria-live="polite">
              {at + 1} of {cards.length}
            </span>
            <button type="button" className="btn quiet small icon" data-do={`deck:${page}:next`} aria-label="Next change" onClick={() => step(1)}>
              <Icon name="down" />
            </button>
          </span>
        )}
        <button type="button" className={landing ? 'btn' : 'btn pri'} data-do={`prop:${name}`} onClick={() => showChange(change.proposal.spec.sessionId ?? '', name)}>
          {landing ? 'Open change' : 'Review change'}
        </button>
      </div>
    </div>
  );
}
