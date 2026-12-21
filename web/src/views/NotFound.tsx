import { AppLink } from '../components/AppLink';
import { routes } from '../routes';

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
