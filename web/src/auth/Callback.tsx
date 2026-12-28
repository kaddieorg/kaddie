import { useEffect, useRef, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';

import { ApiError } from '../api/errors';
import { Text } from '../components/Text';
import { useServices } from '../services';

export function Callback() {
  const { auth } = useServices();
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const [error, setError] = useState<ApiError | null>(null);
  const [retrying, setRetrying] = useState(false);
  // The code is single use and the pending state is consumed on read: run once, even under StrictMode.
  const started = useRef(false);

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    auth.completeSignIn(params).then(
      (to) => navigate(to, { replace: true }),
      (e: unknown) => setError(e instanceof ApiError ? e : new ApiError(0, 'SignInFailed', 'sign-in failed')),
    );
  }, [auth, params, navigate]);

  if (!error) {
    return (
      <main className="signin" id="main">
        <h1>Signing in…</h1>
      </main>
    );
  }
  return (
    <main className="signin" id="main">
      <h1>Sign-in failed</h1>
      <div className="readfail" role="alert">
        <p>
          The identity provider or kaddie-ui reported: <Text value={error.code} />
        </p>
        {error.message ? (
          <p>
            <Text value={error.message} />
          </p>
        ) : null}
      </div>
      <button
        type="button"
        className="btn pri"
        disabled={retrying}
        onClick={() => {
          setRetrying(true);
          void auth.startSignIn('/').catch(() => setRetrying(false));
        }}
      >
        Try again
      </button>
    </main>
  );
}
