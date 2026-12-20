import { Route, Routes } from 'react-router-dom';

import { AuthProvider } from './auth/AuthProvider';
import { Callback } from './auth/Callback';
import { RequireAuth } from './auth/RequireAuth';
import { CALLBACK_PATH } from './routes';
import { Shell } from './Shell';
import { NOT_IN_RELEASE, NotFound, NotInRelease } from './views/NotInRelease';
import { ProposalList, ProposalReview } from './views/proposals';
import { ScopeView } from './views/scope';
import { SessionList, SessionView } from './views/sessions';
import { Runbook, SystemView } from './views/system';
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
          <Route index element={<SessionList />} />
          <Route path="sessions" element={<SessionList />} />
          <Route path="sessions/:id" element={<SessionView {...(reconnectDelay ? { reconnectDelay } : {})} />} />
          <Route path="proposals" element={<ProposalList />} />
          <Route path="proposals/:name" element={<ProposalReview />} />
          <Route path="scope" element={<ScopeView />} />
          <Route path="triggers" element={<TriggerList />} />
          <Route path="triggers/:name" element={<TriggerView />} />
          <Route path="system" element={<SystemView />} />
          <Route path="system/runbook" element={<Runbook />} />
          {NOT_IN_RELEASE.map((r) => (
            <Route key={r.path} path={r.path} element={<NotInRelease title={r.title} />} />
          ))}
          <Route path="*" element={<NotFound />} />
        </Route>
      </Routes>
    </AuthProvider>
  );
}
