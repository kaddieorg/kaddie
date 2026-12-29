/* The Details panel of one session: the case file, the objects Kaddie read, what the session used, and whether it
   may be deleted. The Changes section is summary.proposals, each drawn from its live SREProposal (change.ts
   changeSummary). */
import { arr, num, obj, str, strs } from '../api/decode';
import type { ObjectRefData, SessionSummary, WireRecord } from '../api/types';
import { isUndecided, type OpenStage } from './change';

export type HypothesisStatus = 'Open' | 'Confirmed' | 'Rejected';

export interface Hypothesis {
  text: string;
  status: HypothesisStatus;
  word: 'Open' | 'Confirmed' | 'Ruled out';
  icon: 'question' | 'check' | 'close';
}

export interface CaseFile {
  findings: string[];
  hypotheses: Hypothesis[];
  openQuestions: string[];
  nextSteps: string[];
}

export interface Details {
  /** Null when the session has no case_file record: "Kaddie has not written a case file in this session." */
  caseFile: CaseFile | null;
  changes: string[];
  objects: ObjectRefData[];
  /**
   * "And N more", or null.
   */
  moreObjects: string | null;
  /** In the order drawn. `code` marks a value drawn as code. */
  usage: { label: string; value: string; code: boolean }[];
}

export const NO_CASE_FILE = 'Kaddie has not written a case file in this session.';

const HYPOTHESIS: Record<HypothesisStatus, Pick<Hypothesis, 'word' | 'icon'>> = {
  Open: { word: 'Open', icon: 'question' },
  Confirmed: { word: 'Confirmed', icon: 'check' },
  Rejected: { word: 'Ruled out', icon: 'close' },
};

function hypothesis(v: unknown): Hypothesis {
  const o = obj(v);
  const status: HypothesisStatus = o.status === 'Confirmed' || o.status === 'Rejected' ? o.status : 'Open';
  return { text: str(o.text), status, ...HYPOTHESIS[status] };
}

function caseFile(data: unknown): CaseFile {
  const doc = obj(obj(data).document);
  return {
    findings: arr(doc.findings).map((f) => str(obj(f).text)),
    hypotheses: arr(doc.hypotheses).map(hypothesis),
    openQuestions: strs(doc.openQuestions),
    nextSteps: strs(doc.nextSteps),
  };
}

const OBJECTS_SHOWN = 12;

export function details(records: readonly WireRecord[], summary: SessionSummary, me: string): Details {
  let newest: unknown;
  let turns = 0;
  let toolCalls = 0;
  let read = 0;
  let written = 0;
  let model = '';
  const people = new Set<string>();
  for (const r of records) {
    const d = obj(r.data);
    if (r.type === 'case_file') newest = r.data;
    else if (r.type === 'message') people.add(r.actor.replace(/^human:/, ''));
    else if (r.type === 'tool_call') toolCalls += 1;
    else if (r.type === 'llm_turn') {
      turns += 1;
      read += num(d.inputTokens) ?? 0;
      written += num(d.outputTokens) ?? 0;
      model = str(d.model);
    }
  }
  const more = summary.objects.length - OBJECTS_SHOWN;
  const row = (label: string, value: string, code = false) => ({ label, value, code });
  return {
    caseFile: newest === undefined ? null : caseFile(newest),
    changes: summary.proposals,
    objects: summary.objects.slice(0, OBJECTS_SHOWN),
    // "at least", for a list the server cut.
    moreObjects: summary.objectsTruncated ? `And at least ${Math.max(more, 0) + 1} more` : more > 0 ? `And ${more} more` : null,
    usage: [
      row('People', [...people].map((p) => (p === me ? 'you' : p)).join(', ') || 'Nobody has written here'),
      row('Runs', String(summary.counts.runs)),
      row('Model turns', String(turns)),
      row('Tool calls', String(toolCalls)),
      row('Tokens read', read.toLocaleString('en-GB')),
      row('Tokens written', written.toLocaleString('en-GB')),
      row('Model', model || 'None yet', true),
      row('Records', String(summary.counts.records)),
    ],
  };
}

export interface Deletion {
  /** The button is off while one of the session's changes is open. */
  allowed: boolean;
  /** Under the button while it is off, else null. */
  why: string | null;
}

/** `open` is where each of the session's open changes is. */
export function deletion(open: readonly OpenStage[]): Deletion {
  if (open.length === 0) return { allowed: true, why: null };
  const undecided = open.filter(isUndecided);
  if (undecided.length === 0) return { allowed: false, why: 'Its pull request is still open.' };
  return { allowed: false, why: `${undecided.includes('api') ? 'Apply or dismiss' : 'Dismiss'} its open ${undecided.length === 1 ? 'change' : 'changes'} first.` };
}
