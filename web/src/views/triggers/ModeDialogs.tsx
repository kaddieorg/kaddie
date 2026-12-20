import { useState } from 'react';

import { ApiError } from '../../api/errors';
import type { TriggerItem } from '../../api/k8s';
import { Dialog } from '../../components/Dialog';
import { ErrorNotice } from '../../components/ErrorNotice';
import { Text } from '../../components/Text';
import { useK8sApi } from '../../services';
import { formatInt } from '../../format';
import { modeOf, promoteVerdict } from './model';

interface Props {
  trigger: TriggerItem;
  firing: number;
  onCancel: () => void;
  onDone: () => void;
}

function useModePatch(name: string, mode: 'Shadow' | 'Active', onDone: () => void) {
  const k8s = useK8sApi();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const run = async () => {
    setBusy(true);
    setError(null);
    try {
      await k8s.patchTriggerMode(name, mode);
      onDone();
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the patch failed'));
    } finally {
      setBusy(false);
    }
  };
  return { busy, error, run };
}

export function PromoteDialog({ trigger, firing, onCancel, onDone }: Props) {
  const name = trigger.metadata.name;
  const verdict = promoteVerdict(trigger);
  const { busy, error, run } = useModePatch(name, 'Active', onDone);
  return (
    <Dialog
      title={`Promote ${name} to Active`}
      onCancel={onCancel}
      actions={
        <>
          <button type="button" onClick={onCancel}>
            Cancel
          </button>
          <button type="button" className="primary" disabled={busy || !verdict.ok} onClick={() => void run()}>
            Promote to Active
          </button>
        </>
      }
    >
      {verdict.ok ? null : (
        <p role="alert" className="field-error">
          <strong>This trigger can’t be promoted.</strong> <Text value={verdict.reason} />
        </p>
      )}
      <p>
        Promoting makes <Text value={name} /> start a session for <strong>every condition that holds now</strong>, and for each one that matches after.{' '}
        {firing > 0 ? (
          <>
            <strong>{formatInt(firing)}</strong> Shadow {firing === 1 ? 'instance is' : 'instances are'} firing now, so {formatInt(firing)}{' '}
            {firing === 1 ? 'session starts' : 'sessions start'} the moment you confirm.
          </>
        ) : (
          <>No Shadow instance is firing now, so nothing starts until something matches.</>
        )}
      </p>
      <p className="muted">Sessions are bounded by the daily budget in the chart and by the trigger’s cooldown. Return to Shadow stops new ones.</p>
      {error ? <ErrorNotice error={error} doing="promote the trigger" /> : null}
    </Dialog>
  );
}

export function ReturnDialog({ trigger, onCancel, onDone }: Omit<Props, 'firing'>) {
  const name = trigger.metadata.name;
  const { busy, error, run } = useModePatch(name, 'Shadow', onDone);
  return (
    <Dialog
      title={`Return ${name} to Shadow`}
      onCancel={onCancel}
      actions={
        <>
          <button type="button" onClick={onCancel}>
            Cancel
          </button>
          <button type="button" className="primary" disabled={busy} onClick={() => void run()}>
            Return to Shadow
          </button>
        </>
      }
    >
      <p>
        <Text value={name} /> stops starting sessions. It records what it would have done instead, in new Shadow instances. Sessions it already started
        stay as they are.
      </p>
      {error ? <ErrorNotice error={error} doing="return the trigger to Shadow" /> : null}
    </Dialog>
  );
}

export const isActive = (t: TriggerItem): boolean => modeOf(t) === 'Active';
