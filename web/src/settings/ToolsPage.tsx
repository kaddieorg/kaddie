/* Settings, Tools: the sources Kaddie reads outside the cluster, its built-in tools, and what Kaddie can be asked to do
   with a source: add, edit, fix or remove it. */
import { useEffect, useId, useRef, useState, type RefObject } from 'react';

import type { Tool, ToolCatalog, ToolSource } from '../api/tools';
import { Text } from '../components/Text';
import { useFeedActions } from '../feed/actions';
import { useData } from '../services';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import { plural } from '../ui/words';
import { AddSource } from './AddSource';
import { ChangeDeck } from './ChangeDeck';
import { PageHeader, Read, stopOf, useReadAgainWhenApplied, WhyOff } from './parts';
import { editAsk, removeAsk, type SourceForm } from './source';

/* The words for why a source is not served, keyed by the reason the server gives (docs/tools.md). Fixed text. */
const REASONS: Readonly<Record<string, readonly [string, string]>> = {
  Disabled: ['Turned off', 'Its entry in the chart’s values has enabled: false.'],
  ConfigInvalid: ['Its settings have a mistake', 'The kaddie-tools log names the key. It comes back once the values are fixed and reloaded.'],
  SecretNotMounted: ['Its Secret is missing', 'Create the Secret in kaddie-system. The source comes back by itself within about 2 minutes.'],
  SecretKeyMissing: ['Its Secret is missing a key', 'Add the key that the source’s auth or headers name. The source comes back by itself within about 2 minutes.'],
  CAInvalid: ['Its CA bundle can’t be read', 'Fix the ca.crt key of the ConfigMap or Secret the source names.'],
  Unreachable: ['The server isn’t answering', 'kaddie-tools keeps trying, first every 5 seconds and at most every 5 minutes.'],
  ProtocolUnsupported: ['The server speaks an MCP version Kaddie doesn’t', 'It comes back when the server changes.'],
};

const reasonText = (reason: string): string => {
  const [what, then] = REASONS[reason] ?? [reason, ''];
  return then ? `${what}. ${then}` : `${what}.`;
};

/** The panel and the open source. They are kept while the person looks at another Settings page. */
export interface ToolsView {
  adding: boolean;
  form: SourceForm;
  /** The one source whose tools and actions are shown. */
  open: string;
}

export interface ToolsPageProps {
  view: ToolsView;
  onView: (view: ToolsView) => void;
  /** The scrolling region, which the panel brings back to its top. */
  scroller: RefObject<HTMLElement | null>;
}

export function ToolsPage({ view, onView, scroller }: ToolsPageProps) {
  const data = useData();
  const catalog = useResource(data.toolCatalog);
  useReadAgainWhenApplied('tools', () => void catalog.refresh());
  const opener = useRef<HTMLButtonElement>(null);
  /* Where the focus goes once the panel has opened or closed. */
  const [moved, setMoved] = useState<'in' | 'back' | null>(null);
  useEffect(() => {
    if (moved === 'in') {
      if (scroller.current) scroller.current.scrollTop = 0;
      document.getElementById('src-name')?.focus();
    }
    if (moved === 'back') opener.current?.focus();
    setMoved(null);
  }, [moved, scroller]);

  const show = (adding: boolean) => {
    onView({ ...view, adding });
    setMoved(adding ? 'in' : 'back');
  };
  const found = catalog.value;

  return (
    <>
      <PageHeader title="Tools">
        Read only toolset Kaddie can access while it works. Add sources to expose tools outside of the cluster, such as your aggregated logs, metrics and service catalog.
      </PageHeader>
      <ChangeDeck page="tools" />
      {view.adding && <AddSource form={view.form} onForm={(form) => onView({ ...view, form })} onClose={() => show(false)} taken={found?.sources.map((s) => s.name) ?? []} />}
      <section aria-labelledby="h-src">
        <div className="shead">
          <h2 id="h-src">Sources</h2>
          {!view.adding && (
            <button ref={opener} type="button" className="btn" data-do="srcadd" onClick={() => show(true)}>
              <Icon name="plus" />
              Add a source
            </button>
          )}
        </div>
        <Read of={catalog} what="the tools" rows={3}>
          {(value) =>
            value ? (
              <Sources sources={value.sources} open={view.open} onOpen={(open) => onView({ ...view, open })} />
            ) : (
              <p className="soft">This version of Kaddie can’t list its tools here yet.</p>
            )
          }
        </Read>
      </section>
      {/* The route's one answer covers both lists, so what stands in for them is said once, above. */}
      {(found || (found === undefined && !catalog.error)) && (
        <section aria-labelledby="h-own">
          <h2 id="h-own">Built in</h2>
          <BuiltIn catalog={found} loading={catalog.loading} />
        </section>
      )}
    </>
  );
}

function Sources({ sources, open, onOpen }: { sources: readonly ToolSource[]; open: string; onOpen: (name: string) => void }) {
  if (!sources.length) {
    return (
      <p className="none">
        No source yet. Kaddie works with its built-in tools, which read the cluster. Add a source to let it read your dashboards, metrics or runbooks too.
      </p>
    );
  }
  const up = sources.filter((s) => !s.reason).length;
  return (
    <>
      <p className="lead">{up === sources.length ? `All ${up} sources are ready.` : `${up} of ${sources.length} sources are ready.`}</p>
      <ul className="trigs">
        {sources.map((source) => (
          <Source key={source.name} source={source} open={open === source.name} onToggle={() => onOpen(open === source.name ? '' : source.name)} />
        ))}
      </ul>
    </>
  );
}

function Source({ source, open, onToggle }: { source: ToolSource; open: boolean; onToggle: () => void }) {
  const served = source.tools.filter((t) => !t.reason).length;
  const refused = source.tools.length - served;
  const kind = source.type === 'mcp' ? 'MCP server' : source.type === 'http' ? 'HTTP API' : '';
  return (
    <li>
      <button type="button" className="trow" data-do={`srcopen:${source.name}`} aria-expanded={open} onClick={onToggle}>
        <span className={`st ${source.reason ? 'bad' : 'ok'}`}>
          <Icon name={source.reason ? 'bad' : 'check'} />
        </span>
        <span className="it">
          <b>
            <code>
              <Text value={source.name} />
            </code>{' '}
            {kind && <small>{kind}</small>}
          </b>
          {source.reason ? (
            <span className="goal">{reasonText(source.reason)}</span>
          ) : (
            <>
              {source.summary && (
                <span className="goal">
                  <Text value={source.summary} />
                </span>
              )}
              <span className="meta">
                <span>
                  {plural(served, 'tool')}
                  {source.type === 'mcp' ? ', loaded when a session needs them' : ''}
                </span>
                {refused > 0 && <span>{refused} not served</span>}
              </span>
            </>
          )}
        </span>
        <Icon name="down" className="chev" />
      </button>
      {open && (
        <>
          {source.tools.length > 0 && <ToolList tools={source.tools} />}
          <SourceActions source={source} />
        </>
      )}
    </li>
  );
}

function SourceActions({ source: { name, reason } }: { source: ToolSource }) {
  const { compose } = useFeedActions();
  const id = useId();
  const stop = stopOf(useResource(useData().runState).value);
  const why = stop ? id : undefined;
  return (
    <div className="srcacts">
      <WhyOff cant="change a source" id={id} />
      <div className="acts">
        <button type="button" className={reason ? 'btn pri' : 'btn'} data-do={`srceditask:${name}`} disabled={!!stop} aria-describedby={why} onClick={() => compose(editAsk(name))}>
          <Icon name="edit" />
          {reason ? 'Fix source' : 'Edit source'}
        </button>
        <button type="button" className="btn t-bad" data-do={`srcdelask:${name}`} disabled={!!stop} aria-describedby={why} onClick={() => compose(removeAsk(name))}>
          <Icon name="trash" />
          Remove source
        </button>
      </div>
    </div>
  );
}

function ToolList({ tools, flat }: { tools: readonly Tool[]; flat?: boolean }) {
  return (
    <ul className={flat ? 'tlist flat' : 'tlist'}>
      {tools.map((tool) => (
        <li key={tool.name}>
          <code>
            <Text value={tool.name} />
          </code>
          <span>{tool.reason ? `Not served. ${reasonText(tool.reason)}` : <Text value={tool.description} />}</span>
        </li>
      ))}
    </ul>
  );
}

function BuiltIn({ catalog, loading }: { catalog: ToolCatalog | undefined | null; loading: boolean }) {
  if (!catalog) {
    return loading ? (
      <div className="holds" aria-hidden="true">
        <div className="hold" />
        <div className="hold" />
      </div>
    ) : null;
  }
  return (
    <>
      <p className="lead">{plural(catalog.builtin.length, 'tool')} that read this cluster and draft changes. They need no setup.</p>
      <ToolList tools={catalog.builtin} flat />
    </>
  );
}
