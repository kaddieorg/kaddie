import { useEffect, useState } from 'react';

import { useUiStore } from '../services';
import { useUi } from '../state/ui';

const SHOWN_MS = 6000;

/** One line at the bottom of the window, for six seconds: what just happened, and sometimes one button. */
export function Toast() {
  const ui = useUiStore();
  const toast = useUi(ui, (s) => s.toast);
  const [on, setOn] = useState(false);
  useEffect(() => {
    if (!toast) return;
    setOn(true);
    const t = setTimeout(() => setOn(false), SHOWN_MS);
    return () => clearTimeout(t);
  }, [toast]);
  return (
    <div id="say" role="status" className={on ? 'on' : undefined}>
      {toast ? <span>{toast.text}</span> : null}
      {toast?.action ? (
        <button type="button" onClick={toast.action.run}>
          {toast.action.label}
        </button>
      ) : null}
    </div>
  );
}
