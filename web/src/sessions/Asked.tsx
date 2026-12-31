/* What a change asks for: read access, a repository, or its requests as they are. */
import type { RepositoryRequest } from '../api/exec';
import { Text } from '../components/Text/Text';
import { markWords, type Mark } from '../data/ownership';
import { useData } from '../services';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import type { ClosedBlock, GitBlock, OpenBlock } from './change';
import { AccessTable, ChangeTable, Said, type Folds } from './ChangeTable';
import { DeployPaths } from './DeployPaths';
import { Code, Rows, type Row } from './parts';

/** Beside an open repository request, when a reconciler deploys Kaddie's settings from git. */
function syncNote(mark: Mark, action: RepositoryRequest['action']): string {
  const [undone, kept] =
    action === 'Add'
      ? ['remove this entry', 'adds it to the manifest, or tells you that it has to be added there by hand']
      : ['undo this change', 'makes it in the manifest, or tells you that it has to be made there by hand'];
  return `${markWords(mark)} deploys Kaddie’s settings from git, so a sync may ${undone}. Once this is applied, Kaddie drafts a pull request that ${kept}.`;
}

/** `open`: it still waits for someone. */
function RepositoryTable({ request, open }: { request: RepositoryRequest; open: boolean }) {
  const run = useResource(useData().runState).value;
  const mark = run?.mark;
  const { name, deployPaths, action } = request;
  // A change of deploy paths names a repository that is registered already.
  const place = action === 'Add' ? request : run?.repositories.find((r) => r.name === name);
  return (
    <Rows
      rows={[
        ['Name', <Code key="n" value={name} />],
        ...(place?.url ? ([['Address', <Code key="a" value={place.url} />]] satisfies Row[]) : []),
        ...(place ? ([['Target branch', <Code key="b" value={place.targetBranch} />]] satisfies Row[]) : []),
        ['Deploy paths', deployPaths.length ? <DeployPaths paths={deployPaths} /> : action === 'Add' ? 'None yet' : 'None'],
      ]}
    >
      {open && mark && (
        <p className="kube">
          <Icon name="clock" />
          <span>
            <Text value={syncNote(mark, action)} />
          </span>
        </p>
      )}
    </Rows>
  );
}

interface AskedProps {
  block: OpenBlock | ClosedBlock | GitBlock;
  repository?: RepositoryRequest | undefined;
  folds: Folds;
  /** How a Feed card draws it. */
  cut?: boolean;
}

export function Asked({ block, repository, folds, cut }: AskedProps) {
  if (!block.access && !repository) return <ChangeTable block={block} folds={folds} cut={cut} />;
  return (
    <>
      {block.access ? <AccessTable access={block.access} /> : repository && <RepositoryTable request={repository} open={block.state === 'open'} />}
      {block.requests.map((r) => (
        <Said key={r.index} request={r} />
      ))}
    </>
  );
}
