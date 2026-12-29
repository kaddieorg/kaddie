import { describe, expect, it } from 'vitest';

import { renderCommand } from './DeployPaths';

describe('the command of a deploy path', () => {
  const path = { name: 'web', path: 'web' };
  it('keeps each argument one word', () => {
    expect(renderCommand({ ...path, tool: 'Helm', namespace: 'shop', extraArgs: ['--name-template', 'web', '--set', "motd=it's $HOME; ls", ''] })).toBe(
      "helm template . --namespace shop --name-template web --set 'motd=it'\\''s $HOME; ls' ''",
    );
    expect(renderCommand({ ...path, tool: 'Kustomize', namespace: 'shop', extraArgs: ['--enable-alpha-plugins'] })).toBe('kubectl kustomize . --enable-alpha-plugins');
  });

  it('names the namespace Helm renders into when the path has none, and has nothing to run for plain files', () => {
    expect(renderCommand({ ...path, tool: 'Helm' })).toBe('helm template . --namespace default');
    expect(renderCommand({ ...path, tool: 'Plain' })).toBe('');
  });
});
