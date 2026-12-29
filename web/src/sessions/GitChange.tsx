import type { Preview } from '../api/exec';
import { Text } from '../components/Text/Text';
import { useData } from '../services';
import { useResource, type ReadView } from '../state/resource';
import type { GitBlock } from './change';
import { ChangeTable, Warned, type Folds } from './ChangeTable';
import { GitEdits, type GitEdit } from './GitEdits';
import { GIT_STAGES } from './gitStage';
import { Failure, Spin } from './parts';

function InCluster({ block, folds }: { block: GitBlock; folds: Folds }) {
  const { render, requests } = block;
  if (render?.state === 'working') {
    return (
      <p className="roll" role="status">
        <Spin />
        <span>Working out what this changes in the cluster</span>
      </p>
    );
  }
  return (
    <>
      {render?.state === 'problem' && (
        <Warned>
          {render.lead && (
            <>
              <b>
                <Text value={render.lead} />
              </b>{' '}
            </>
          )}
          <Text value={render.text} />
        </Warned>
      )}
      {requests.length > 0 && <ChangeTable block={block} folds={folds} />}
      {render?.state === 'done' && requests.length === 0 && <p className="soft">Nothing changes in the cluster.</p>}
    </>
  );
}

function Repository({ name }: { name: string }) {
  const branch = useResource(useData().runState).value?.repositories.find((r) => r.name === name)?.targetBranch;
  return (
    <p className="by">
      Pull request to{' '}
      <code>
        <Text value={name} />
      </code>
      {branch && (
        <>
          , into{' '}
          <code>
            <Text value={branch} />
          </code>
        </>
      )}
    </p>
  );
}

/** The two halves of a Git change: what the pull request edits, and what that does to the cluster. */
export function GitParts({ block, edits, folds, preview }: { block: GitBlock; edits: readonly GitEdit[]; folds: Folds; preview: ReadView<Preview> }) {
  return (
    <>
      <section className="part">
        <div className="parthead">
          <h4 aria-level={3}>In git</h4>
          <Repository name={block.repository} />
        </div>
        <GitEdits name={block.name} edits={edits} folds={folds} />
      </section>
      {block.render && (
        <section className="part">
          <div className="parthead">
            <h4 aria-level={3}>In the cluster</h4>
            {GIT_STAGES[block.stage].ahead && <p className="by">Once the pull request is merged and synced</p>}
          </div>
          <InCluster block={block} folds={folds} />
          {preview.error && preview.value === undefined && <Failure error={preview.error} what="what the cluster holds now" retry={preview.refresh} />}
        </section>
      )}
    </>
  );
}
