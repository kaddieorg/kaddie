import type { DeployPath } from '../api/k8s';
import { Text } from '../components/Text/Text';
import { Code } from './parts';

/** One word of a shell command, quoted unless every shell reads it as it is. */
const word = (s: string): string => (/^[\w@%+=:,./-]+$/.test(s) ? s : `'${s.replaceAll("'", "'\\''")}'`);

/** What kaddie-git-adapter runs in the folder of a deploy path (pkg/render), or '' when it reads the files as they are. */
export function renderCommand({ tool, namespace, extraArgs = [] }: DeployPath): string {
  if (tool === 'Helm') return ['helm', 'template', '.', '--namespace', namespace || 'default', ...extraArgs].map(word).join(' ');
  if (tool === 'Kustomize') return ['kubectl', 'kustomize', '.', ...extraArgs].map(word).join(' ');
  return '';
}

export function DeployPaths({ paths }: { paths: readonly DeployPath[] }) {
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
