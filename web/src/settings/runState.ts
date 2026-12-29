/* How the run state is changed from Settings, General, and the texts the page hands over for it. Pure. */
import type { RunMode, RunState } from '../data';
import type { Mark } from '../data/ownership';
import { MODE } from '../shell/Band';
import { inGit } from './trigger';

/**
 * Who changes the run state. While changes are paused nothing Kaddie drafts can be carried out, so the page writes it
 * (`page`), or the person edits the manifest when a reconciler deploys the SREConfig (`manifest`). A halt is lifted
 * outside the page.
 */
export type Way = 'kaddie' | 'page' | 'manifest' | 'outside';

export function wayOf({ mode, mark }: RunState): Way {
  if (mode === 'Halted') return 'outside';
  if (mode === 'Enabled') return 'kaddie';
  return mark ? 'manifest' : 'page';
}

/** Asks Kaddie to move to `to`. */
export function modeMessage(to: RunMode, reason: string, mark: Mark | null): string {
  return `${MODE[to].act}.${inGit('SREConfig default', mark)} Reason: ${reason}`;
}

/** The lines to set in the manifest of SREConfig/default. */
export const modeYaml = (to: RunMode, reason: string, me: string): string =>
  `spec:\n  mode: ${to}\n  reason: "${reason}"\n  changedBy: ${yamlString(me)}`;

/** The command docs/runbook.md gives to undo a halt. */
export function resumeCommand(me: string): string {
  const patch = JSON.stringify({ spec: { mode: 'Enabled', reason: '<why>', changedBy: me } });
  return `kubectl patch sreconfig default --type merge \\\n  -p '${patch.replaceAll("'", "'\\''")}'`;
}

/** The first SREConfig of a new install, as charts/kaddie/templates/NOTES.txt gives it. */
export const FIRST_CONFIG = `apiVersion: kaddie.org/v1alpha1
kind: SREConfig
metadata:
  name: default
spec:
  mode: Enabled
  reason: "Enabled after review"`;

export const CREATE_COMMAND = `kubectl apply -f - <<'YAML'\n${FIRST_CONFIG}\nYAML`;

/** Quoted unless YAML reads the bare word as that same string. */
const yamlString = (s: string): string => (/^(?!(?:true|false|null|yes|no|on|off)$)[a-z][\w.@:-]*\w$/i.test(s) ? s : JSON.stringify(s));
