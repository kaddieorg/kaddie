import { useState } from 'react';
import { useSearchParams } from 'react-router-dom';

import { isApiError } from '../api/errors';
import { useServices } from '../services';

export function SignIn({ returnTo }: { returnTo: string }) {
  const { auth, tokens } = useServices();
  const [params] = useSearchParams();
  const [error, setError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const reason = tokens.signedOutReason();

  const go = async () => {
    setBusy(true);
    setError(null);
    try {
      await auth.startSignIn(returnTo, params.get('login_hint') ?? undefined);
    } catch (e) {
      setError(e);
      setBusy(false);
    }
  };

  return (
    <main className="signin" id="main">
      <h1>Kaddie</h1>
      {reason === 'expired' ? <p role="status">Your sign-in expired. Sign in again to continue where you were.</p> : null}
      {reason === 'signed-out' ? <p role="status">You are signed out.</p> : null}
      <p>Sign in with your organisation&apos;s identity provider to read what the agent did and talk to it.</p>
      <button type="button" className="btn pri" disabled={busy} onClick={() => void go()}>
        Sign in
      </button>
      {error ? <p className="readfail" role="alert">Couldn’t start sign-in. {isApiError(error) ? error.message : 'The request failed.'}</p> : null}
    </main>
  );
}
