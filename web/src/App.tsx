import { Route, Routes } from 'react-router-dom';

import { AuthProvider } from './auth/AuthProvider';
import { Callback } from './auth/Callback';
import { RequireAuth } from './auth/RequireAuth';
import { CALLBACK_PATH } from './routes';
import { Shell } from './Shell';
import { Inbox } from './views/inbox';
import { NotFound } from './views/NotFound';
import { PolicySimulator, PolicyView } from './views/policy';
import { ProposalList, ProposalReview } from './views/proposals';
import { RecurrenceView } from './views/recurrence';
import { ResourceView } from './views/resources';
import { ScopeView } from './views/scope';
import { SessionList, SessionView } from './views/sessions';
import { Runbook, SystemView } from './views/system';
import { TimelineView } from './views/timeline';
import { TriggerList, TriggerView } from './views/triggers';

export function App({ reconnectDelay }: { reconnectDelay?: (attempt: number) => number } = {}) {
  return (
    <AuthProvider>
      <Routes>
        <Route path={CALLBACK_PATH} element={<Callback />} />
        <Route
          element={
            <RequireAuth>
              <Shell />
            </RequireAuth>
          }
        >
          <Route index element={<Inbox />} />
          <Route path="sessions" element={<SessionList />} />
          <Route path="sessions/:id" element={<SessionView {...(reconnectDelay ? { reconnectDelay } : {})} />} />
          <Route path="proposals" element={<ProposalList />} />
          <Route path="proposals/:name" element={<ProposalReview />} />
          <Route path="scope" element={<ScopeView />} />
          <Route path="triggers" element={<TriggerList />} />
          <Route path="triggers/:name" element={<TriggerView />} />
          <Route path="system" element={<SystemView />} />
          <Route path="system/runbook" element={<Runbook />} />
          <Route path="resources/:group/:version/:resource/:namespace/:name" element={<ResourceView />} />
          <Route path="timeline" element={<TimelineView />} />
          <Route path="recurrence" element={<RecurrenceView />} />
          <Route path="policy" element={<PolicyView />} />
          <Route path="policy/simulate" element={<PolicySimulator />} />
          <Route path="policy/:protection" element={<PolicyView />} />
          <Route path="*" element={<NotFound />} />
        </Route>
      </Routes>
    </AuthProvider>
  );
}
