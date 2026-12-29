/* Settings, Repositories: the git repositories registered in SREConfig, and "Add a repository". The page writes
   nothing itself: it gives the commands for the Secret and hands the rest to Kaddie. */
import { useEffect, useId, useRef, type RefObject } from 'react';

import type { DeployPath, Repository } from '../api/k8s';
import { DocsLink } from '../components/AppLink/DocsLink';
import { Text } from '../components/Text';
import { markWords } from '../data/ownership';
import { useFeedActions } from '../feed/actions';
import { useData, useServices } from '../services';
import { useResource } from '../state/resource';
import { say } from '../state/ui';
import { Icon } from '../ui/Icon';
import { plural } from '../ui/words';
import { AskKaddie, CopyBlock, PageHeader, Read, stopOf, WhyOff } from './parts';
import {
  BLANK_REPOSITORY,
  createSecret,
  deployPathsAsk,
  hostOf,
  isComplete,
  isRegistered,
  patchSecret,
  registerAsk,
  renderCommand,
  repositoryProblems,
  UNCHECKED,
  type Health,
  type RepositoryForm,
} from './repositories';

/** The form and the open repository. They are kept while the person looks at another Settings page. */
export interface RepositoriesView {
  adding: boolean;
  form: RepositoryForm;
  /** The one repository that is open. */
  open: string;
}

export interface RepositoriesPageProps {
  view: RepositoriesView;
  onView: (view: RepositoriesView) => void;
  /** The scrolling region, which the form brings back to its top. */
  scroller: RefObject<HTMLElement | null>;
}

const NONE: readonly Repository[] = [];

export function RepositoriesPage({ view, onView, scroller }: RepositoriesPageProps) {
  const run = useResource(useData().runState);
  const registered = run.value?.repositories ?? NONE;
  const mark = run.value?.mark;
  const opener = useRef<HTMLButtonElement>(null);

  // The form has done its work once its repository joins the list.
  const before = useRef(registered);
  useEffect(() => {
    const joined = view.adding && isRegistered(view.form, registered) && !isRegistered(view.form, before.current);
    before.current = registered;
    if (joined) onView({ ...view, adding: false, form: BLANK_REPOSITORY });
  }, [registered, view, onView]);

  const show = (adding: boolean) => {
    onView({ ...view, adding });
    requestAnimationFrame(() => {
      if (!adding) return opener.current?.focus();
      if (scroller.current) scroller.current.scrollTop = 0;
      document.getElementById('repo-url')?.focus();
    });
  };

  return (
    <>
      <PageHeader title="Repositories">
        Git repositories that deploy to this cluster. For an object deployed from one, Kaddie proposes a pull request instead of a change in the cluster.
      </PageHeader>
      {mark && (
        <p className="soft">
          <Text value={`Kaddie’s settings are deployed from git by ${markWords(mark)}.`} /> When you add a repository here, Kaddie also drafts a pull request that adds it to the
          manifest that declares them.
        </p>
      )}
      {view.adding && <AddRepository form={view.form} onForm={(form) => onView({ ...view, form })} onClose={() => show(false)} registered={registered} />}
      <section aria-labelledby="h-repos">
        <div className="shead">
          <h2 id="h-repos">Repositories</h2>
          {!view.adding && (
            <button ref={opener} type="button" className="btn" data-do="repoadd" onClick={() => show(true)}>
              <Icon name="plus" />
              Add a repository
            </button>
          )}
        </div>
        <Read of={run} what="the repositories" rows={2}>
          {({ repositories }) =>
            repositories.length ? (
              <ul className="trigs repos">
                {repositories.map((r) => (
                  <RepositoryRow
                    key={r.name}
                    repository={r}
                    health={UNCHECKED}
                    open={view.open === r.name}
                    onToggle={() => onView({ ...view, open: view.open === r.name ? '' : r.name })}
                  />
                ))}
              </ul>
            ) : (
              <p className="none">No repository is registered yet.</p>
            )
          }
        </Read>
      </section>
    </>
  );
}

interface RepositoryRowProps {
  repository: Repository;
  health: Health;
  open: boolean;
  onToggle: () => void;
}

function RepositoryRow({ repository, health, open, onToggle }: RepositoryRowProps) {
  const { name, url = '', targetBranch, deployPaths = [] } = repository;
  return (
    <li>
      <button type="button" className="trow" data-do={`repoopen:${name}`} aria-expanded={open} onClick={onToggle}>
        <span className={`st ${health.look}`}>
          <Icon name={health.icon} />
        </span>
        <span className="it">
          <b>
            <Code value={name} />{' '}
            <small>
              <Text value={url.replace(/^\w+:\/\//, '')} />
            </small>
          </b>
          {health.words && <span className="goal">{health.words}</span>}
          <span className="meta">
            <span>
              Target branch <Code value={targetBranch} />
            </span>
            <span>{deployPaths.length ? plural(deployPaths.length, 'deploy path') : 'No deploy paths'}</span>
          </span>
        </span>
        <Icon name="down" className="chev" />
      </button>
      {open && <RepositoryBody repository={repository} health={health} />}
    </li>
  );
}

function RepositoryBody({ repository, health }: Pick<RepositoryRowProps, 'repository' | 'health'>) {
  const { name, url = '', targetBranch, deployPaths = [] } = repository;
  const { ui } = useServices();
  const { compose } = useFeedActions();
  const stop = stopOf(useResource(useData().runState).value);
  const why = useId();
  const host = hostOf(url);
  return (
    <div className="tbody">
      <dl className="kv">
        <dt>Address</dt>
        <dd>
          <Code value={url} />
        </dd>
        <dt>Target branch</dt>
        <dd>
          <Code value={targetBranch} />
        </dd>
        {host && (
          <>
            <dt>Credential</dt>
            <dd>
              Key <Code value={host} /> in the Secret <code>kaddie-git-credentials</code>, {health.credential}
            </dd>
          </>
        )}
        <dt>Last read</dt>
        <dd>{health.lastRead}</dd>
      </dl>
      <div>
        <h3>Deploy paths</h3>
        <p className="soft">
          A deploy path is a folder of this repository that is deployed to this cluster. Kaddie renders it with the command shown, so it can say what an edit changes in the
          cluster before you open a pull request.
        </p>
        {deployPaths.length ? (
          <DeployPaths paths={deployPaths} />
        ) : (
          <p className="none">No deploy paths yet. Kaddie can’t say what an edit in this repository changes in the cluster.</p>
        )}
      </div>
      <WhyOff cant="change the deploy paths" paused id={why} />
      <div className="acts">
        <button type="button" className="btn" data-do={`repopaths:${name}`} disabled={!!stop} aria-describedby={stop ? why : undefined} onClick={() => compose(deployPathsAsk(name))}>
          Change deploy paths
        </button>
      </div>
      <p className="soft">
        To remove a repository, <DocsLink onClick={() => say(ui, 'The docs page for this isn’t written yet.')}>see the docs</DocsLink>.
      </p>
    </div>
  );
}

function DeployPaths({ paths }: { paths: readonly DeployPath[] }) {
  return (
    <ul className="dpaths">
      {paths.map((d, i) => {
        const command = renderCommand(d);
        return (
          <li key={i}>
            <b>
              <Code value={d.name} />
            </b>
            <span className="soft">
              Folder <Code value={d.path} />
              {d.namespace && (
                <>
                  , namespace <Code value={d.namespace} />
                </>
              )}
            </span>
            {command ? (
              <code className="cmd">
                <Text value={command} />
              </code>
            ) : (
              <span className="soft">Plain YAML files, read as they are</span>
            )}
          </li>
        );
      })}
    </ul>
  );
}

function Code({ value }: { value: string }) {
  return (
    <code>
      <Text value={value} />
    </code>
  );
}

interface AddRepositoryProps {
  form: RepositoryForm;
  onForm: (form: RepositoryForm) => void;
  onClose: () => void;
  registered: readonly Repository[];
}

function AddRepository({ form, onForm, onClose, registered }: AddRepositoryProps) {
  const errors = repositoryProblems(form, registered);
  const field = (key: keyof RepositoryForm) => ({ id: `repo-${key}`, value: form[key], error: errors[key], onChange: (value: string) => onForm({ ...form, [key]: value.trim() }) });
  return (
    <section className="adder" aria-labelledby="h-addrepo">
      <div className="shead">
        <h2 id="h-addrepo">Add a repository</h2>
        <button type="button" className="btn quiet small icon" data-do="repoadd" aria-label="Close" title="Close" onClick={onClose}>
          <Icon name="close" />
        </button>
      </div>
      <p className="lead">Kaddie needs two things to work with a repository: a token for its git host, and an entry in Kaddie’s settings. Fill this in and follow the steps.</p>
      <div className="asks">
        <h3>Before you add a repository</h3>
        <ul>
          <li>Scope the token to this repository: read it, push branches and open pull requests. Nothing else.</li>
          <li>Protect the target branch on the git host, so a pull request needs a review from a person. Kaddie doesn’t check this.</li>
        </ul>
      </div>
      <Field {...field('url')} label="Address" placeholder="https://git.example.com/acme/platform-apps" />
      <div className="grid2">
        <Field {...field('name')} label="Name" placeholder="platform-apps" hint="What Kaddie calls it." />
        <Field {...field('branch')} label="Target branch" placeholder="main" hint="Pull requests merge into this branch." />
      </div>
      <div className="out" aria-live="polite">
        {isComplete(form, registered) ? <Steps form={form} /> : <p className="soft">Fill in the address, the name and the target branch to get next steps.</p>}
      </div>
    </section>
  );
}

interface FieldProps {
  id: string;
  label: string;
  value: string;
  placeholder: string;
  error: string;
  hint?: string;
  onChange: (value: string) => void;
}

function Field({ id, label, value, placeholder, error, hint, onChange }: FieldProps) {
  return (
    <div className={error ? 'fld bad' : 'fld'}>
      <label htmlFor={id}>{label}</label>
      <input
        id={id}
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

function Steps({ form }: { form: RepositoryForm }) {
  const { ui } = useServices();
  const host = hostOf(form.url);
  return (
    <ol className="todo">
      <li>
        <b>Create a token on the git host</b>
        <p className="soft">
          For this repository only, allowed to read it, push branches and open pull requests. See{' '}
          <DocsLink onClick={() => say(ui, 'The steps are in docs/deployment.md, under “Access to the git host”.')}>the docs</DocsLink> for each git host.
        </p>
      </li>
      <li>
        <b>Add the token to the Secret</b>
        <CopyBlock name="repo.create" text={createSecret(host)} />
        <p className="soft">
          If the Secret already exists, add a key to it instead. Skip this step if it already has a key for {host} and that token can reach this repository too.
        </p>
        <CopyBlock name="repo.patch" text={patchSecret(host)} />
      </li>
      <li>
        <b>Kaddie takes care of the rest</b>
        <p className="soft">
          Kaddie will use your reconciler settings to try and figure out what objects deploy to this cluster from this repository, and draft the necessary change. If it can’t
          work this out, it will ask you for help in the chat session.
        </p>
        <AskKaddie act="repoask" message={registerAsk(form)} />
      </li>
    </ol>
  );
}
