import { stringify } from 'yaml';

import type { ReadType, RequestPreview } from '../../api/exec';
import { Text } from '../../components/Text';
import { groupLabel } from '../scope/model';

export function ReadProposalSection({ type }: { type: ReadType }) {
  return (
    <section aria-label="Read proposal">
      <h2>Read proposal</h2>
      <p>
        The agent asks to read the type <Text value={type.resource} /> in API group <Text value={groupLabel(type.group)} />
        {type.group === '' ? ' (the empty group)' : ''}. Executing it adds one rule that lets the agent get, list and watch that type to the
        ClusterRole kaddie-agent-read. The resulting role is shown below once the preview returns.
      </p>
    </section>
  );
}

export function ResultingRole({ requests }: { requests: RequestPreview[] }) {
  const withRole = requests.filter((r) => r.role !== undefined && r.role !== null);
  if (withRole.length === 0) return null;
  return (
    <>
      {withRole.map((r) => {
        const label = withRole.length === 1 ? 'Resulting role' : `Resulting role after request ${r.index + 1}`;
        return (
          <section key={r.index} aria-label={label}>
            <h2>{label}</h2>
            <p className="muted">The ClusterRole kaddie-agent-read as the server-side dry run leaves it, in full.</p>
            <div className="request-body" tabIndex={0}>
              <Text value={stringify(r.role)} block />
            </div>
          </section>
        );
      })}
    </>
  );
}
