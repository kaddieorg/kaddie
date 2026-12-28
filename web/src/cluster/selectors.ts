/* Label selectors, matched in the browser as the API server matches them. */
import type { LabelSelector } from './types';

/** Whether a selector picks these labels. A null selector picks nothing; an empty one picks everything. */
export function selects(selector: LabelSelector | null, labels: Readonly<Record<string, string>>): boolean {
  if (!selector) return false;
  const has = (k: string) => Object.prototype.hasOwnProperty.call(labels, k);
  return (
    Object.entries(selector.matchLabels).every(([k, v]) => has(k) && labels[k] === v) &&
    selector.matchExpressions.every(({ key, operator, values }) => {
      if (operator === 'In') return has(key) && values.includes(labels[key]!);
      if (operator === 'NotIn') return !has(key) || !values.includes(labels[key]!);
      if (operator === 'Exists') return has(key);
      if (operator === 'DoesNotExist') return !has(key);
      return false;
    })
  );
}
