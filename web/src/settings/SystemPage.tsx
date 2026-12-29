/* Settings, System: the parts of Kaddie and the model it calls. */
import type { DeploymentItem } from '../api/k8s';
import { PermissionError } from '../api/errors';
import { Text } from '../components/Text';
import type { LanguageModel } from '../data/languageModel';
import { useData } from '../services';
import { failureText } from '../sessions/parts';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import { PageHeader, Read } from './parts';

/* The parts of Kaddie, in the order the page lists them, and what each does. Fixed text keyed by the Deployment's name. */
const WHAT: Readonly<Record<string, string>> = {
  'kaddie-sessions': 'Keeps every session and runs the triggers',
  'kaddie-agent': 'Does the work of each run: reads, reasons and drafts',
  'kaddie-tools': 'Makes every read for the agent, and creates its drafts',
  'kaddie-ui': 'This page. Applies changes as the person who is signed in',
  'kaddie-git-adapter': 'Renders changes to files in git and opens their pull requests',
};
const ORDER = Object.keys(WHAT);

export function partsOf(deployments: readonly DeploymentItem[]) {
  const rank = (name: string) => (ORDER.includes(name) ? ORDER.indexOf(name) : ORDER.length);
  return deployments
    .map((d) => {
      const want = d.spec?.replicas ?? 1;
      const ready = d.status?.readyReplicas ?? 0;
      // A part scaled to nothing does none of its work.
      return { name: d.metadata.name, what: WHAT[d.metadata.name] ?? '', want, ready, down: ready < want || want === 0 };
    })
    .sort((a, b) => rank(a.name) - rank(b.name) || a.name.localeCompare(b.name));
}

export function SystemPage() {
  const data = useData();
  const parts = useResource(data.systemParts);
  const model = useResource(data.languageModel);
  const down = parts.value ? partsOf(parts.value).filter((p) => p.down).length : 0;
  return (
    <>
      <PageHeader title="System">
        {parts.value?.length ? (down ? `${down === 1 ? '1 part' : `${down} parts`} of Kaddie ${down === 1 ? 'isn’t' : 'aren’t'} fully ready.` : 'Every part of Kaddie is ready.') : null}
      </PageHeader>
      <section aria-labelledby="h-parts">
        <h2 id="h-parts">Parts</h2>
        <Read of={parts} what="the parts of Kaddie" rows={5}>
          {(items) => <Parts items={items} />}
        </Read>
      </section>
      <section aria-labelledby="h-llm">
        <h2 id="h-llm">Language model</h2>
        {/* Someone who may not read the ConfigMap gets one line in place of the numbers. */}
        {model.value === undefined && model.error instanceof PermissionError ? (
          <p className="soft">{failureText(model.error, '')}</p>
        ) : (
          <Read of={model} what="the language model" rows={1}>
            {(m) => <Model model={m} />}
          </Read>
        )}
      </section>
    </>
  );
}

function Parts({ items }: { items: readonly DeploymentItem[] }) {
  if (!items.length) return <p className="soft">There are no Deployments in kaddie-system.</p>;
  return (
    <ul className="rows">
      {partsOf(items).map((part) => (
        <li key={part.name}>
          <span className={`st ${part.down ? 'bad' : 'ok'}`}>
            <Icon name={part.down ? 'bad' : 'check'} />
          </span>
          <span className="it">
            <b>
              <code>
                <Text value={part.name} />
              </code>
            </b>
            {part.what && <span className="meta">{part.what}</span>}
          </span>
          <span className="val">
            {part.ready} of {part.want} ready
          </span>
        </li>
      ))}
    </ul>
  );
}

function Model({ model }: { model: LanguageModel | null }) {
  if (!model) return <p className="soft">There is no ConfigMap kaddie-agent in kaddie-system, so there is no model to show.</p>;
  return (
    <dl className="kv">
      <dt>Provider</dt>
      <dd>{model.provider ? <Text value={model.provider} /> : 'Not set'}</dd>
      <dt>Model</dt>
      <dd>{model.model ? <code><Text value={model.model} /></code> : 'Not set'}</dd>
      <dt>Endpoint</dt>
      <dd>{model.endpoint ? <code><Text value={model.endpoint} /></code> : 'Not set'}</dd>
    </dl>
  );
}
