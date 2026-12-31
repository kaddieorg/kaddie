/* What to do outside the page to start Kaddie: lift a halt, or create the SREConfig of a new install. */
import { useState } from 'react';

import type { RunState } from '../data';
import { useMe } from '../sessions/useChange';
import { NOT_SET_UP } from '../shell/Band';
import { CopyBlock } from './parts';
import { createCommand, firstConfig, modeYaml, resumeCommand } from './runState';

export function Halted({ state }: { state: RunState }) {
  const me = useMe() || '<username>';
  if (state.missing) return <NotSetUp me={me} />;
  return (
    <div className="confirm">
      {state.mark ? (
        <>
          <p>
            <b>Kaddie is halted.</b> No session starts, so Kaddie can’t make this change for you. To start it again, set this in the manifest of <code>SREConfig default</code>, in git, with
            a reason. It takes effect when that is merged and synced.
          </p>
          <CopyBlock name="resume.yaml" text={modeYaml('Enabled', '<why>', me)} />
        </>
      ) : (
        <>
          <p>
            <b>Kaddie is halted.</b> No session starts, so Kaddie can’t make this change for you. To start it again, run:
          </p>
          <CopyBlock name="resume.cmd" text={resumeCommand(me)} />
        </>
      )}
      <p>Starting resumes nothing by itself: stopped runs stay stopped, and triggers fire the next time they match.</p>
    </div>
  );
}

const HOW = [
  ['kubectl', 'With kubectl'],
  ['git', 'In git'],
] as const;

/** A missing object carries no mark, so the page can't know how this cluster is run and the person picks. */
function NotSetUp({ me }: { me: string }) {
  const [how, setHow] = useState<(typeof HOW)[number][0]>('kubectl');
  return (
    <div className="confirm">
      <p>
        <b>{NOT_SET_UP}.</b> The object <code>SREConfig default</code> doesn’t exist, and a new install stays halted until it does. Create it to start Kaddie.
      </p>
      <div className="seg" role="group" aria-label="How to create it">
        {HOW.map(([key, label]) => (
          <button key={key} type="button" data-do={`setup:${key}`} aria-pressed={how === key} onClick={() => setHow(key)}>
            {label}
          </button>
        ))}
      </div>
      {how === 'git' ? (
        <>
          <p>Commit this file to the repository your reconciler deploys to this cluster. Kaddie starts when it is merged and synced.</p>
          <CopyBlock name="create.yaml" text={firstConfig(me)} />
        </>
      ) : (
        <>
          <p>Run this against the cluster. Kaddie starts at once.</p>
          <CopyBlock name="create.cmd" text={createCommand(me)} />
        </>
      )}
    </div>
  );
}
