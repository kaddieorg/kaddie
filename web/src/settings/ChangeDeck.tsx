/* The card at the top of a Settings page for a change that edits what the page is about: where the change is while it
   waits, and that it is rolling out until the cluster has caught up. Two or more are one card with a pager. Its button
   opens the change in the drawer. */
import { useState } from 'react';

import { Text } from '../components/Text';
import { useFeedActions } from '../feed/actions';
import type { SettingsPage } from '../routes';
import { useData } from '../services';
import { isUndecided } from '../sessions/change';
import { headline } from '../sessions/changeWords';
import { GIT_STAGES } from '../sessions/gitStage';
import { Failure } from '../sessions/parts';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import { usePageChanges, type PageChanges } from './usePageChanges';
import type { PageChange } from './waiting';

/** What the card says of where the change is, and its colour. */
function lookOf({ stage, rolling }: PageChange): { tag: string; look: string } {
  if (rolling) return { tag: stage === 'api' ? 'Applied, rolling out' : 'Merged, rolling out', look: 'prop landing' };
  const { strip, tone } = GIT_STAGES[stage === 'api' ? 'review' : stage];
  return { tag: strip, look: tone === 'ask' ? 'prop waiting' : 'prop' };
}

export function ChangeDeck({ page }: { page: SettingsPage }) {
  return <Deck page={page} {...usePageChanges(page)} />;
}

/** The card of a page that reads its changes itself. */
export function Deck({ page, proposals, changes }: PageChanges & { page: SettingsPage }) {
  const { showChange } = useFeedActions();
  const kinds = useResource(useData().kinds);
  /* By name, so that a newer change arriving does not turn the card over under the reader. */
  const [shown, setShown] = useState('');

  if (proposals.value === undefined) {
    return proposals.error ? <Failure error={proposals.error} what="the changes" retry={() => void proposals.refresh()} /> : null;
  }
  if (kinds.value === undefined && !kinds.error) return null;
  const nameAt = (i: number) => changes[(i + changes.length) % changes.length]!.view.proposal.metadata.name;
  const at = Math.max(0, changes.findIndex((c) => c.view.proposal.metadata.name === shown));
  const change = changes[at];
  if (!change) return null;
  const name = nameAt(at);
  const { tag, look } = lookOf(change);
  const review = !change.rolling && isUndecided(change.stage);
  const many = changes.length > 1;
  const step = (by: number) => setShown(nameAt(at + by));

  return (
    <div className={many ? 'deck' : undefined} role={many ? 'group' : undefined} aria-label={many ? `${changes.length} changes to review` : undefined}>
      <div className={look}>
        <p className="tag">{tag}</p>
        <b>
          <Text value={headline(change.view, kinds.value ?? (() => undefined))} />
        </b>
        {many && (
          <span className="pager">
            <button type="button" className="btn quiet small icon" data-do={`deck:${page}:prev`} aria-label="Previous change" onClick={() => step(-1)}>
              <Icon name="down" />
            </button>
            <span aria-live="polite">
              {at + 1} of {changes.length}
            </span>
            <button type="button" className="btn quiet small icon" data-do={`deck:${page}:next`} aria-label="Next change" onClick={() => step(1)}>
              <Icon name="down" />
            </button>
          </span>
        )}
        <button type="button" className={review ? 'btn pri' : 'btn'} data-do={`prop:${name}`} onClick={() => showChange(change.view.proposal.spec.sessionId ?? '', name)}>
          {review ? 'Review change' : 'Open change'}
        </button>
      </div>
    </div>
  );
}
