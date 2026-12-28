import { Link } from 'react-router-dom';

import { canPlace } from '../../cluster/kinds';
import { Text } from '../Text';
import { objectLabel, objectRoute, type ObjectRefFields } from './resource';

/**
 * The name of a Kubernetes object, as a link that shows it on the Cluster page. The name is cluster
 * data, so it is drawn through Text. A kind the page does not draw, or `onCluster` false (the object is not
 * in the cluster), gives the name as plain code.
 */
export function ObjectRef({ onCluster = true, ...fields }: ObjectRefFields & { onCluster?: boolean }) {
  const label = objectLabel(fields);
  if (!onCluster || !canPlace(fields.apiGroup ?? '', fields.kind)) {
    return (
      <code>
        <Text value={label} />
      </code>
    );
  }
  return (
    <Link className="obj" to={objectRoute(fields)} aria-label={`Show ${label} on the Cluster page`}>
      <Text value={label} />
    </Link>
  );
}
