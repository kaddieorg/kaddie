import { useEffect } from 'react';

import { AppLink } from '../components/AppLink';
import { routes } from '../routes';

export function NotInRelease({ title }: { title: string }) {
  useEffect(() => {
    document.title = `${title} · Kaddie`;
  }, [title]);
  return (
    <div className="view">
      <h1>{title}</h1>
      <p role="note">This view is not in this release.</p>
      <p>
        You can read and start sessions in <AppLink to={routes.sessions()}>Sessions</AppLink>, review proposals in{' '}
        <AppLink to={routes.proposals()}>Proposals</AppLink> and see the kill switch in <AppLink to={routes.system()}>System</AppLink>.
      </p>
    </div>
  );
}

export const NOT_IN_RELEASE: readonly { path: string; title: string }[] = [
  { path: 'triggers', title: 'Trigger workbench' },
  { path: 'triggers/:name', title: 'Trigger' },
  { path: 'resources/:group/:version/:resource/:namespace/:name', title: 'Resource view' },
  { path: 'timeline', title: 'Agent change timeline' },
  { path: 'recurrence', title: 'Recurrence view' },
  { path: 'policy', title: 'Policy viewer' },
  { path: 'policy/simulate', title: 'Policy simulator' },
  { path: 'policy/:protection', title: 'Protection' },
];

export function NotFound() {
  return (
    <div className="view">
      <h1>Page not found</h1>
      <p>
        There is no page at this address. Go to <AppLink to={routes.sessions()}>Sessions</AppLink>.
      </p>
    </div>
  );
}
