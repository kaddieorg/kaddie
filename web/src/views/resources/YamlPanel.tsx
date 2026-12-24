import { stringify } from 'yaml';

import type { KubeObject } from '../../api/resources';
import { CopyButton } from '../../components/CopyLink';
import { Text } from '../../components/Text';

/** The live object as the viewer read it, with managedFields folded away from the main text. */
export function YamlPanel({ object }: { object: KubeObject }) {
  const { managedFields, ...metadata } = object.metadata ?? {};
  const main = stringify({ ...object, metadata });
  const folded = Array.isArray(managedFields) && managedFields.length > 0 ? stringify(managedFields) : '';
  return (
    <section aria-label="YAML">
      <h2>YAML</h2>
      <p role="note" className="muted">
        This is your own read of the object, not redacted. The agent saw a redacted version of the same object, so it may have seen less than this.
      </p>
      <Text value={main} block />
      <CopyButton text={main} label="Copy YAML" />
      {folded ? (
        <details>
          <summary>managedFields ({Array.isArray(managedFields) ? managedFields.length : 0} entries, folded)</summary>
          <Text value={folded} block />
        </details>
      ) : null}
    </section>
  );
}
