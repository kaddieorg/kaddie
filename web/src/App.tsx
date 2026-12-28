import { Navigate, Route, Routes } from 'react-router-dom';

import { AuthProvider } from './auth/AuthProvider';
import { Callback } from './auth/Callback';
import { RequireAuth } from './auth/RequireAuth';
import { ClusterPage } from './cluster/ClusterPage';
import { CALLBACK_PATH, routes } from './routes';
import { SessionsPage, SettingsPage } from './shell/pages';
import { Shell } from './shell/Shell';

export function App() {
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
          <Route index element={<ClusterPage />} />
          <Route path="cluster" element={<ClusterPage />} />
          <Route path="sessions" element={<SessionsPage />} />
          <Route path="sessions/:id" element={<SessionsPage />} />
          <Route path="settings" element={<Navigate to={routes.settings('general')} replace />} />
          <Route path="settings/:page" element={<SettingsPage />} />
          {/* An unknown address opens the Cluster page. No old address is kept alive. */}
          <Route path="*" element={<ClusterPage />} />
        </Route>
      </Routes>
    </AuthProvider>
  );
}
