export type Source = 'Human' | 'Trigger';
export type RunState = 'Queued' | 'Claimed' | 'Running' | 'Completed' | 'Failed' | 'Aborted';
export type Outcome = 'Completed' | 'Failed' | 'Aborted';
export type Integrity = 'Ok' | 'IntegrityFailed';

export interface ObjectRefData {
  apiGroup: string;
  kind: string;
  namespace: string;
  name: string;
}

export interface CurrentRun {
  id: string;
  state: RunState;
  attempt: number;
  queuedBy: 'Human' | 'Trigger';
  queuedAt: string;
  firstClaimSeq: number;
  humanInput?: boolean;
}

export interface LastRun {
  id: string;
  outcome: Outcome;
  reason: string;
  endedAt: string;
  summary: string;
  /** When a run that ended with a wait is followed by the next one. */
  wakeAt?: string;
}

export interface SessionSummary {
  v: number;
  id: string;
  createdAt: string;
  lastActivityAt: string;
  source: Source;
  requestedBy: string;
  trigger?: string;
  triggerInstance?: string;
  fire?: number;
  title: string;
  counts: { runs: number; proposals: number; records: number; bytes: number };
  participants: string[];
  namespaces: string[];
  clusterWide: boolean;
  objects: ObjectRefData[];
  objectsTruncated: boolean;
  currentRun?: CurrentRun;
  followUpPending: boolean;
  lastRun?: LastRun;
  proposals: string[];
  lastSeq: number;
  lastInputSeq: number;
  integrity: Integrity;
}

export interface WireRecord {
  v: number;
  seq: number;
  ts: string;
  session: string;
  run: string;
  actor: string;
  type: string;
  hash: string;
  prev: string;
  data: unknown;
}

export interface ListSessionsResponse {
  sessions: SessionSummary[];
  nextPageToken?: string;
}

export type ObjectSubject = { apiVersion: string; resource: string; namespace: string; name: string };
export type WebhookSubjectName = string;
export type ScheduleSubject = null;
export type TriggerInstanceSubject = ObjectSubject | WebhookSubjectName | ScheduleSubject;

export interface TriggerInstance {
  id: string;
  trigger: string;
  triggerUID?: string;
  mode: 'Shadow' | 'Active';
  source: 'watch' | 'schedule' | 'webhook';
  subject: TriggerInstanceSubject;
  currentlyFiring: boolean;
  lastFired?: string;
  countFired: number;
  signal?: unknown;
}

export interface ListTriggerInstancesResponse {
  instances: TriggerInstance[];
  nextPageToken?: string;
}

export interface GetSessionResponse {
  summary: SessionSummary;
  records: WireRecord[];
  nextSeq: number;
  more: boolean;
}

export interface StartSessionResponse {
  sessionId: string;
  runId: string;
  seq: number;
}

export interface PostMessageResponse {
  seq: number;
  runQueued: boolean;
  followUpPending: boolean;
}

export interface PublicConfig {
  issuer: string;
  clientID: string;
  scopes: string[];
  authorizationEndpoint: string;
  endSession: boolean;
  inboxRefreshSeconds: number;
  maxConcurrentPreviews: number;
  clientErrorReporting: boolean;
  proposalExpirySeconds: number;
  recurrenceThreshold?: number;
  version: string;
}

export interface WhoAmI {
  username: string;
  uid?: string;
  groups?: string[];
  extra?: Record<string, string[]>;
}

export type FollowEndReason = 'VisibilityLost' | 'Deleted' | 'LeaderLost' | 'ServerShutdown' | 'SlowConsumer' | (string & {});
