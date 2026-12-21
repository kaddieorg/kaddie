import { Link } from 'react-router-dom';

import type { NodeState } from '../../api/resources';
import { Text } from '../Text';
import { objectLabel, objectRoute, type ObjectRefFields } from './resource';

export interface ObjectRefProps extends ObjectRefFields {
  state?: NodeState;
}

export function ObjectRef({ state = 'ok', ...fields }: ObjectRefProps) {
  const label = <Text value={objectLabel(fields)} />;
  if (state === 'no-access') {
    return (
      <span className="object-ref object-ref-label">
        {label} <span className="object-ref-state">(no access)</span>
      </span>
    );
  }
  if (state === 'not-found') {
    return (
      <span className="object-ref object-ref-label">
        {label} <span className="object-ref-state">(not found)</span>
      </span>
    );
  }
  return (
    <Link className="object-ref" to={objectRoute(fields)}>
      {label}
    </Link>
  );
}
