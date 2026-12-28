/* The "Add a source" panel of Settings, Tools. It writes what to copy and fills the message box; it sends nothing
   and holds no credential. */
import { useRef, type ReactNode } from 'react';

import { Text } from '../components/Text';
import { useFeedActions } from '../feed/actions';
import { useServices } from '../services';
import { say } from '../state/ui';
import { Icon } from '../ui/Icon';
import { BLANK_TOOL, kaddieSteps, sourceAsk, sourceOutput, sourceProblems, type SourceForm, type SourceOutput, type SourceTool } from './source';

export interface AddSourceProps {
  form: SourceForm;
  onForm: (form: SourceForm) => void;
  onClose: () => void;
  /** The names already in use. */
  taken: readonly string[];
}

const TYPES = [
  ['mcp', 'MCP server'],
  ['http', 'HTTP API'],
] as const;

const AUTHS = [
  ['bearer', 'Token'],
  ['basic', 'User name and password'],
  ['none', 'Nothing'],
] as const;

function Field({ id, label, value, placeholder, error, hint, onChange }: { id: string; label: string; value: string; placeholder: string; error?: string | undefined; hint?: string; onChange: (value: string) => void }) {
  return (
    <div className={error ? 'fld bad' : 'fld'}>
      <label htmlFor={`src-${id}`}>{label}</label>
      <input
        id={`src-${id}`}
        className="inp"
        value={value}
        placeholder={placeholder}
        autoComplete="off"
        spellCheck={false}
        aria-invalid={error ? true : undefined}
        aria-describedby={error ? `e-${id}` : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
      {error ? (
        <p className="err" id={`e-${id}`}>
          {error}
        </p>
      ) : hint ? (
        <p className="soft">{hint}</p>
      ) : null}
    </div>
  );
}

function Choice<T extends string>({ label, field, options, value, onPick, hint }: { label: string; field: string; options: readonly (readonly [T, string])[]; value: T; onPick: (value: T) => void; hint: ReactNode }) {
  return (
    <div className="fld">
      <span className="lbl" id={`l-${field}`}>
        {label}
      </span>
      <div className="seg" role="group" aria-labelledby={`l-${field}`}>
        {options.map(([key, text]) => (
          <button key={key} type="button" data-do={`srcset:${field}:${key}`} aria-pressed={value === key} onClick={() => onPick(key)}>
            {text}
          </button>
        ))}
      </div>
      <p className="soft">{hint}</p>
    </div>
  );
}

export function AddSource({ form, onForm, onClose, taken }: AddSourceProps) {
  const errors = sourceProblems(form, taken);
  const out = sourceOutput(form, taken);
  const set = (change: Partial<SourceForm>) => onForm({ ...form, ...change });

  return (
    <section className="adder" aria-labelledby="h-add">
      <div className="shead">
        <h2 id="h-add">Add a source</h2>
        <button type="button" className="btn quiet small icon" data-do="srcadd" aria-label="Close" title="Close" onClick={onClose}>
          <Icon name="close" />
        </button>
      </div>
      <p className="lead">
        A source is added where Kaddie is installed, not here: it takes a Secret, an entry in the chart’s values and one <code>helm upgrade</code>. Fill this in and copy what it
        writes.
      </p>
      <div className="asks">
        <h3>Before you add a source</h3>
        <ul>
          <li>The credential should be read only. You should not grant the Kaddie agent write permissions into an external system.</li>
          <li>The tool should not return sensitive data in its responses, since they would be passed to an LLM.</li>
        </ul>
      </div>
      <div className="grid2">
        <Field
          id="name"
          label="Name"
          value={form.name}
          placeholder="grafana"
          error={errors.name}
          hint="It starts every tool name Kaddie sees, so keep it short."
          onChange={(name) => set({ name: name.trim() })}
        />
        <Choice
          label="Kind of source"
          field="type"
          options={TYPES}
          value={form.type}
          onPick={(type) => set({ type })}
          hint={form.type === 'mcp' ? 'Every tool the server offers becomes available. Kaddie loads the ones it needs.' : 'You list each tool. It sends one GET request.'}
        />
      </div>
      <Field
        id="url"
        label="Address"
        value={form.url}
        placeholder={form.type === 'mcp' ? 'http://grafana-mcp.monitoring.svc:8000/mcp' : 'https://catalog.internal/api'}
        error={errors.url}
        onChange={(url) => set({ url: url.trim() })}
      />
      <Choice
        label="How Kaddie signs in to it"
        field="auth"
        options={AUTHS}
        value={form.auth}
        onPick={(auth) => set({ auth })}
        hint={form.auth === 'none' ? 'Only for a source inside the cluster that needs no credential.' : 'The credential stays in a Secret that only kaddie-tools mounts.'}
      />
      {form.type === 'http' && <HttpTools tools={form.tools} errors={errors} onTools={(tools) => set({ tools })} />}
      <div className="out" aria-live="polite">
        {out ? (
          <Steps form={form} out={out} />
        ) : (
          <p className="soft">Fill in the name, the address{form.type === 'http' ? ' and each tool' : ''} to get the Secret command and the values to copy.</p>
        )}
      </div>
    </section>
  );
}

function HttpTools({ tools, errors, onTools }: { tools: readonly SourceTool[]; errors: Record<string, string>; onTools: (tools: SourceTool[]) => void }) {
  const box = useRef<HTMLDivElement>(null);
  const set = (i: number, change: Partial<SourceTool>) => onTools(tools.map((t, k) => (k === i ? { ...t, ...change } : t)));
  const add = () => {
    onTools([...tools, BLANK_TOOL]);
    requestAnimationFrame(() => box.current?.querySelector<HTMLInputElement>(`#src-t${tools.length}name`)?.focus());
  };
  const remove = (i: number) => {
    onTools(tools.filter((_, k) => k !== i));
    // The button that was pressed goes with its tool.
    requestAnimationFrame(() => box.current?.querySelector<HTMLButtonElement>('[data-do="srctool"]')?.focus());
  };
  return (
    <div className="srctools" ref={box}>
      <h3>Tools</h3>
      {tools.map((tool, i) => (
        <div key={i} className="tool">
          <div className="grid2">
            <Field id={`t${i}name`} label="Tool name" value={tool.name} placeholder="get_service_owner" error={errors[`t${i}name`]} onChange={(name) => set(i, { name })} />
            <Field id={`t${i}path`} label="Path" value={tool.path} placeholder="/services/{service}" error={errors[`t${i}path`]} onChange={(path) => set(i, { path })} />
          </div>
          <Field
            id={`t${i}desc`}
            label="What it returns"
            value={tool.desc}
            placeholder="Find the owning team and on-call rotation for a service."
            error={errors[`t${i}desc`]}
            hint="Kaddie reads this to decide when to use the tool."
            onChange={(desc) => set(i, { desc })}
          />
          <Field
            id={`t${i}query`}
            label="Query inputs, separated by commas"
            value={tool.query}
            placeholder="env, region"
            hint="Inputs in the path are required. These are optional."
            onChange={(query) => set(i, { query })}
          />
          {tools.length > 1 && (
            <button type="button" className="btn quiet small" data-do={`srctooldel:${i}`} onClick={() => remove(i)}>
              Remove this tool
            </button>
          )}
        </div>
      ))}
      <button type="button" className="btn small" data-do="srctool" onClick={add}>
        <Icon name="plus" />
        Add another tool
      </button>
    </div>
  );
}

function CopyBlock({ name, text }: { name: 'secret' | 'yaml'; text: string }) {
  const { ui } = useServices();
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      say(ui, 'Copied.');
    } catch {
      say(ui, 'Couldn’t copy. Select the text and copy it by hand.');
    }
  };
  return (
    <div className="copy">
      <pre tabIndex={0}>
        <Text value={text} />
      </pre>
      <button type="button" className="btn small" data-do={`copy:${name}`} onClick={() => void copy()}>
        <Icon name="copy" />
        Copy
      </button>
    </div>
  );
}

function Steps({ form, out }: { form: SourceForm; out: SourceOutput }) {
  const { compose } = useFeedActions();
  return (
    <>
      <ol className="todo">
        {out.secret && (
          <li>
            <b>Create the Secret</b>
            <p className="soft">
              Put the real {form.auth === 'bearer' ? 'token' : 'user name and password'} in place of the {form.auth === 'bearer' ? 'variable' : 'variables'}.
            </p>
            <CopyBlock name="secret" text={out.secret} />
          </li>
        )}
        <li>
          <b>Add this to your chart values</b>
          {form.type === 'http' && <p className="soft">Each input allows 253 characters. Tighten that where you can, with maxLength, pattern or enum.</p>}
          <CopyBlock name="yaml" text={out.yaml} />
        </li>
        <li>
          <b>
            Run your <code>helm upgrade</code> for Kaddie
          </b>
          <p className="soft">
            {out.secret ? 'A new source with a Secret restarts the kaddie-tools pods.' : 'The new source loads within about a minute, with no restart.'} It then appears on this
            page, ready or with the reason it isn’t.
          </p>
        </li>
      </ol>
      <div className="orkaddie">
        <p className="soft">
          {out.secret ? 'Or let Kaddie draft steps 2 & 3. It won’t create the secret, so do step 1 yourself first.' : 'Or let Kaddie draft it.'} When not in git ops mode, make sure
          to add the values to your chart as well, so the next <code>helm upgrade</code> doesn’t remove the new source.
        </p>
        <button type="button" className="btn" data-do="srcask" onClick={() => compose(sourceAsk(form.name, out))}>
          Have Kaddie do {kaddieSteps(out)}
        </button>
      </div>
    </>
  );
}
