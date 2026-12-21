import { useEffect, useState, type FormEvent, type ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';

import { cleanFilters, type AppRoute } from '../../routes';
import { fromLocalInput, objectFilterError, toLocalInput } from './filters';

type Filters<K extends string> = Partial<Record<K, string>>;

export interface FilterFields<K extends string> {
  text: (k: K, label: string, describedBy?: string) => ReactNode;
  time: (k: K, label: string) => ReactNode;
  select: (k: K, label: string, options: readonly string[]) => ReactNode;
  check: (k: K, label: string, on: string) => ReactNode;
}

interface Props<K extends string> {
  /** The form's accessible name. */
  label: string;
  /** Prefix of the field ids, so two forms never share one. */
  idPrefix: string;
  filters: Filters<K>;
  keys: readonly K[];
  /** The route a submitted, cleaned filter set goes to. */
  to: (f: Filters<K>) => AppRoute;
  children: (fields: FilterFields<K>) => ReactNode;
  actions?: ReactNode;
  submitLabel?: string;
}

/**
 * A filter form over URL filters: it keeps a draft, checks the `object` filter, and on submit navigates to the
 * cleaned filter set. The caller lays out the fields.
 */
export function FilterForm<K extends string>({ label, idPrefix, filters, keys, to, children, actions, submitLabel = 'Apply' }: Props<K>) {
  const navigate = useNavigate();
  const [draft, setDraft] = useState<Filters<K>>(filters);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => setDraft(filters), [filters]);
  const set = (k: K, v: string) => setDraft((d) => ({ ...d, [k]: v }));
  const id = (k: K) => `${idPrefix}-${k}`;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const err = objectFilterError((draft as Filters<string>).object?.trim() ?? '');
    setError(err);
    if (!err) navigate(to(cleanFilters(draft, keys)));
  };

  const fields: FilterFields<K> = {
    text: (k, text, describedBy) => (
      <div className="field" key={k}>
        <label htmlFor={id(k)}>{text}</label>
        <input
          id={id(k)}
          type="text"
          value={draft[k] ?? ''}
          onChange={(e) => set(k, e.target.value)}
          aria-invalid={k === 'object' && error !== null}
          {...(describedBy ? { 'aria-describedby': describedBy } : {})}
        />
      </div>
    ),
    time: (k, text) => (
      <div className="field" key={k}>
        <label htmlFor={id(k)}>{text}</label>
        <input id={id(k)} type="datetime-local" value={toLocalInput(draft[k])} onChange={(e) => set(k, fromLocalInput(e.target.value))} />
      </div>
    ),
    select: (k, text, options) => (
      <div className="field" key={k}>
        <label htmlFor={id(k)}>{text}</label>
        <select id={id(k)} value={draft[k] ?? ''} onChange={(e) => set(k, e.target.value)}>
          <option value="">Any</option>
          {options.map((o) => (
            <option key={o} value={o}>
              {o}
            </option>
          ))}
        </select>
      </div>
    ),
    check: (k, text, on) => (
      <div className="field" key={k}>
        <label htmlFor={id(k)}>
          <input id={id(k)} type="checkbox" checked={draft[k] === on} onChange={(e) => set(k, e.target.checked ? on : '')} /> {text}
        </label>
      </div>
    ),
  };

  return (
    <form className="filters" onSubmit={submit} aria-label={label}>
      {children(fields)}
      {error ? (
        <p role="alert" className="field-error">
          {error}
        </p>
      ) : null}
      <div className="filter-actions">
        <button type="submit" className="primary">
          {submitLabel}
        </button>
        {actions}
      </div>
    </form>
  );
}
