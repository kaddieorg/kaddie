import { isProtection } from '../../api/policy';
import { routes } from '../../routes';
import { AppLink } from '../AppLink';
import { Text } from '../Text';

function DangerIcon() {
  return (
    <svg className="danger-icon" viewBox="0 0 16 16" width="16" height="16" aria-hidden="true" focusable="false">
      <path d="M8 1 15.5 14.5H.5Z" />
      <path className="danger-mark" d="M8 6v4M8 11.6v1.2" />
    </svg>
  );
}

/** A reason is plain text, or text with the built-in protection that matched, which the flag links to in the policy viewer. */
export type Reason = string | { text: string; protection?: string };

/** The reason a finding shows: linked only when its code is a catalogue protection. */
export const reasonOf = (f: { reason: string; explanation: string }): Reason =>
  isProtection(f.reason) ? { text: f.explanation, protection: f.reason } : f.explanation;

export interface HighRiskFlagProps {
  reasons?: Reason[];
  banner?: boolean;
}

export function HighRiskFlag({ reasons = [], banner = false }: HighRiskFlagProps) {
  const body = (
    <>
      <span className="high-risk-label">
        <DangerIcon />
        <strong>High risk</strong>
      </span>
      {reasons.length > 0 ? (
        <ul className="high-risk-reasons">
          {reasons.map((r, i) => {
            const { text, protection } = typeof r === 'string' ? { text: r, protection: undefined } : r;
            return (
              <li key={i}>
                <Text value={text} />
                {protection ? (
                  <>
                    {' '}
                    <AppLink to={routes.policyProtection(protection)} className="policy-link">
                      Policy: {protection}
                    </AppLink>
                  </>
                ) : null}
              </li>
            );
          })}
        </ul>
      ) : null}
    </>
  );
  return banner ? (
    <div className="high-risk high-risk-banner" role="alert">
      {body}
    </div>
  ) : (
    <span className="high-risk high-risk-inline">{body}</span>
  );
}
