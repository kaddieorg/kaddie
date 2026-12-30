/* The conversation of one session, folded from its records. Pure, and safe on a window: nothing here needs record
   1, and a record whose partner is outside the window is drawn without it.

   Not drawn: session_started, run_queued, run_claimed, run_resumed, tool_call, context_assembled, case_file (it
   fills Details), proposal_update, a compaction of kind Cleared, and any type this page does not know. */
import { arr, num, obj, str } from '../api/decode';
import type { ObjectRefData, Outcome, SessionSummary, WireRecord } from '../api/types';
import { toolLabel, toolResult, workLabel, type ToolCall } from './toolCalls';

interface At {
  seq: number;
}

export type Entry =
  | (At & {
      kind: 'message';
      ts: string;
      sender: string;
      mine: boolean;
      text: string;
    })
  | (At & {
      kind: 'trigger';
      ts: string;
      trigger: string;
      object: ObjectRefData | null;
      goal: string;
    })
  | (At & {
      kind: 'outcome';
      ts: string;
      proposal: string;
      verb: string;
      icon: 'check' | 'close' | 'bad';
    })
  | (At & { kind: 'kaddie'; text: string })
  | (At & {
      kind: 'work';
      run: string;
      live: boolean;
      label: string;
      calls: [ToolCall, ...ToolCall[]];
    })
  | (At & { kind: 'change'; name: string; uid: string })
  /** The pull request of a change drafted earlier. `seq` is that of the change. */
  | (At & { kind: 'pr'; name: string })
  | (At & { kind: 'summarized' })
  | (At & {
      kind: 'ended';
      outcome: Outcome;
      text: string;
    })
  | (At & {
      kind: 'live';
      text: 'Queued. Kaddie starts when a runner is free.' | 'Kaddie is working';
      /** The second line when a message is waiting, else null. */
      followUp: 'Kaddie will read your last message when this run ends.' | null;
    })
  /** Between two runs: the last one asked to look again at `until`. */
  | (At & { kind: 'waiting'; until: string });

export const SUMMARIZED = 'Kaddie summed up the conversation so far to make room. Everything above is still here for you to read.';

type OutcomeEntry = Extract<Entry, { kind: 'outcome' }>;

/** By the outcome in the signal (pkg/trigger ProposalOutcomeOf). */
const OUTCOMES: Record<string, Pick<OutcomeEntry, 'verb' | 'icon'>> = {
  Executed: { verb: 'Applied', icon: 'check' },
  PartiallyExecuted: { verb: 'Partly applied', icon: 'bad' },
  Failed: { verb: 'Failed', icon: 'bad' },
  Dismissed: { verb: 'Dismissed', icon: 'close' },
  RenderFailed: { verb: 'Couldn’t be rendered', icon: 'bad' },
  PushFailed: { verb: 'Pull request not opened', icon: 'bad' },
  Merged: { verb: 'Merged', icon: 'check' },
  Closed: { verb: 'Pull request closed', icon: 'close' },
};

/** A budget_hit limit in words. The wall clock's is in seconds (pkg/agent/budget.go). */
export function duration(seconds: number): string {
  const h = Math.floor(seconds / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  const s = seconds % 60;
  return `${h ? `${h}h` : ''}${m ? `${m}m` : ''}${s || (!h && !m) ? `${s}s` : ''}`;
}

const counted = (limit: number | null) => (limit === null ? '' : `${limit} `);

const ENDS: Record<string, (limit: number | null) => string> = {
  MaxTurns: (l) => `Kaddie stopped at the limit of ${counted(l)}model turns for one run.`,
  MaxToolCalls: (l) => `Kaddie stopped at the limit of ${counted(l)}tool calls for one run.`,
  MaxInputTokens: () => 'Kaddie stopped at the limit of input tokens for one run.',
  WallClock: (l) => `Kaddie stopped at the time limit for one run${l === null ? '' : ` (${duration(l)})`}.`,
  ProviderError: () => 'This run failed: the model provider returned an error.',
  ContextExhausted: () => 'This run failed: the session has grown too large for the model to read.',
  ToolsUnavailable: () => 'This run failed: Kaddie’s tools could not be reached.',
  IntegrityFailed: () => 'This run failed: the session’s records did not pass their integrity check.',
  ResumeLimit: () => 'This run was interrupted 3 times and was given up.',
  Halted: () => 'This run was stopped by the kill switch.',
};

export function endText(outcome: Outcome, reason: string, limit: number | null): string {
  const what = (Object.hasOwn(ENDS, reason) ? ENDS[reason]?.(limit) : null) ?? `This run ended: ${reason}.`;
  if (outcome === 'Aborted') return what;
  return `${what} ${outcome === 'Failed' ? 'Send a message to try again.' : 'Send a message to carry on.'}`;
}

const asOutcome = (v: unknown): Outcome => (v === 'Completed' || v === 'Aborted' ? v : 'Failed');

function signalObject(v: unknown): ObjectRefData | null {
  const o = obj(v);
  const name = str(o.name);
  return name ? { apiGroup: str(o.apiGroup), kind: str(o.kind), namespace: str(o.namespace), name } : null;
}

/** A change that was approved for a pull request. */
export interface Approved {
  uid: string;
  /** Undefined when the status holds no time. */
  at: string | undefined;
}

export interface ConversationInput {
  records: readonly WireRecord[];
  summary: Pick<SessionSummary, 'currentRun' | 'followUpPending' | 'lastRun'> | null;
  me: string;
  /** By the name of the change. */
  approved?: ReadonlyMap<string, Approved>;
}

export function conversation({ records, summary, me, approved }: ConversationInput): Entry[] {
  const results = new Map<string, unknown>();
  for (const r of records) if (r.type === 'tool_result') results.set(str(obj(r.data).callId), r.data);
  const current = summary?.currentRun;

  const out: Entry[] = [];
  const limits = new Map<string, number>();
  let work: { seq: number; run: string; calls: [ToolCall, ...ToolCall[]] } | null = null;
  const flush = () => {
    if (!work) return;
    out.push({ kind: 'work', seq: work.seq, run: work.run, live: current?.id === work.run, label: workLabel(work.calls), calls: work.calls });
    work = null;
  };
  const push = (e: Entry) => {
    flush();
    out.push(e);
  };

  /* No record marks a pull request, so it goes where its approval falls in time. */
  let due: { seq: number; name: string; at: number }[] = [];

  for (const r of records) {
    const d = obj(r.data);
    due = due.filter(({ seq, name, at }) => {
      const later = Date.parse(r.ts) > at;
      if (later) push({ kind: 'pr', seq, name });
      return !later;
    });
    switch (r.type) {
      case 'message': {
        const sender = r.actor.replace(/^human:/, '');
        push({ kind: 'message', seq: r.seq, ts: r.ts, sender, mine: sender === me, text: str(d.text) });
        break;
      }
      case 'signal': {
        if (d.proposal !== undefined) {
          const outcome = str(obj(d.proposal).outcome);
          push({
            kind: 'outcome',
            seq: r.seq,
            ts: r.ts,
            proposal: str(obj(d.object).name),
            ...((Object.hasOwn(OUTCOMES, outcome) ? OUTCOMES[outcome] : null) ?? { verb: outcome, icon: 'bad' }),
          });
        } else {
          push({ kind: 'trigger', seq: r.seq, ts: r.ts, trigger: str(d.trigger), object: signalObject(d.object), goal: str(d.goal) });
        }
        break;
      }
      case 'llm_turn': {
        const text = str(d.assistantText);
        if (text) push({ kind: 'kaddie', seq: r.seq, text });
        for (const raw of arr(d.toolCalls)) {
          const c = obj(raw);
          const id = str(c.id);
          const name = str(c.name);
          const call: ToolCall = { id, name, label: toolLabel(name, c.arguments), args: JSON.stringify(c.arguments ?? {}, null, 2), result: toolResult(results.get(id)) };
          if (work) work.calls.push(call);
          else work = { seq: r.seq, run: r.run, calls: [call] };
        }
        break;
      }
      case 'proposal_created': {
        const name = str(d.name);
        const uid = str(d.uid);
        push({ kind: 'change', seq: r.seq, name, uid });
        const approval = approved?.get(name);
        if (approval && (!uid || approval.uid === uid)) due.push({ seq: r.seq, name, at: approval.at ? Date.parse(approval.at) : Infinity });
        break;
      }
      case 'budget_hit': {
        const limit = num(d.limit);
        if (limit !== null) limits.set(r.run, limit);
        break;
      }
      case 'compaction':
        if (d.kind === 'Summarized') push({ kind: 'summarized', seq: r.seq });
        break;
      case 'run_ended': {
        flush();
        const reason = str(d.reason);
        const outcome = asOutcome(d.outcome);
        if (reason !== 'Done' && reason !== 'Waiting') out.push({ kind: 'ended', seq: r.seq, outcome, text: endText(outcome, reason, limits.get(r.run) ?? null) });
        break;
      }
    }
  }
  flush();
  for (const { seq, name } of due) out.push({ kind: 'pr', seq, name });
  const next = (records[records.length - 1]?.seq ?? 0) + 1;
  if (current) {
    out.push({
      kind: 'live',
      seq: next,
      text: current.state === 'Queued' ? 'Queued. Kaddie starts when a runner is free.' : 'Kaddie is working',
      followUp: summary?.followUpPending ? 'Kaddie will read your last message when this run ends.' : null,
    });
  } else if (summary?.lastRun?.wakeAt) {
    out.push({ kind: 'waiting', seq: next, until: summary.lastRun.wakeAt });
  }
  return out;
}

/** The line a proposal-outcome signal draws: `lead`, the change, then `tail`. */
export function outcomeLine(entry: OutcomeEntry, headline: string | null) {
  return {
    lead: `${entry.verb}: `,
    /* A change that is no longer stored is named. */
    change: headline === null ? { code: true, text: entry.proposal } : { code: false, text: `“${headline}”` },
    tail: '. Kaddie was told.',
  };
}
