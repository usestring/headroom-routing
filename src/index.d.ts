export interface Subscription {
  id: string;
  sessionCapacity: number;
  sessionRemaining: number;
  sessionResetAt: number;
  weeklyCapacity: number;
  weeklyRemaining: number;
  weeklyResetAt: number;
  sessionBuffer?: number;
  weeklyBuffer?: number;
  sessionReserve?: number;
  weeklyReserve?: number;
  availableAt?: number;
  enabled?: boolean;
  expiresAt?: number;
}

export interface Request {
  at: number;
  spendAt?: number;
  units: number;
  allowedIds?: readonly string[];
  useReservedCapacity?: boolean;
}

export interface AgentReservation {
  id: string;
  subscriptionId: string;
  estimatedUnits: number;
  futureUnits: number;
  completed: boolean;
}

export interface PendingCharge {
  id: string;
  agentId: string;
  spentUnits: number;
  sessionResetAt: number;
  weeklyResetAt: number;
  sessionIncluded: boolean;
  weeklyIncluded: boolean;
}

export interface Ledger {
  agents: readonly AgentReservation[];
  charges: readonly PendingCharge[];
}

export interface Score {
  blockedRequests: number;
  expiredWeeklyUnits: number;
  earlyExpiryUnitMinutes: number;
  sessionExposure: number;
  admissionPressure: number;
}

export interface Candidate {
  id: string;
  score: Score;
  plan: (string | null)[];
}

export interface Selection {
  selectedId: string | null;
  reason: "selected" | "no_capacity";
  retryAt: number | null;
  score: Score;
  plan: (string | null)[];
  candidates: Candidate[];
  projectedHeadroom: { id: string; sessionRemaining: number; weeklyRemaining: number }[];
  exploredStates: number;
  planner: "exact" | "beam";
  optimal: boolean;
}

export interface SelectionInput {
  subscriptions: readonly Subscription[];
  requests: readonly Request[];
  ledger?: Ledger;
  now?: number;
  horizon?: number;
  maxStates?: number;
  planner?: "exact" | "beam";
  beamWidth?: number;
}

export const SESSION_MINUTES: 300;
export const WEEK_MINUTES: 10080;
export function selectSubscription(input: SelectionInput): Selection;
export function compareScores(left: Score, right: Score): -1 | 0 | 1;
export function emptyLedger(): Ledger;
export function reserveAgent(ledger: Ledger, input: { id: string; subscriptionId: string; estimatedUnits: number }): Ledger;
export function recordSpend(ledger: Ledger, input: { id: string; agentId: string; spentUnits: number; sessionResetAt: number; weeklyResetAt: number }): Ledger;
export function reviseFutureSpend(ledger: Ledger, agentId: string, futureUnits: number): Ledger;
export function completeAgent(ledger: Ledger, agentId: string): Ledger;
export function acknowledgeCharges(ledger: Ledger, chargeIds: readonly string[], window: "session" | "weekly"): Ledger;
export function projectedSpend(ledger: Ledger, subscription: Subscription): { futureUnits: number; sessionUnits: number; weeklyUnits: number };

export interface CostEstimatorOptions {
  defaultUnits?: number;
  mode?: "mean" | "quantile";
  quantile?: number;
  minimumSamples?: number;
  maxSamples?: number;
}

export interface CostEstimate {
  units: number;
  sampleCount: number;
  source: "fallback" | "cold_start" | "history";
  mode: "mean" | "quantile";
}

export interface RoutingState {
  subscriptions: readonly Subscription[];
  ledger: Ledger;
  observedAt: number;
  lastAllocatedAt: number;
  revision: number;
}

export interface AllocationInput {
  id: string;
  spendAt?: number;
  at: number;
  estimatedUnits: number;
  expectedRevision: number;
  allowedIds?: readonly string[];
  useReservedCapacity?: boolean;
  forecast?: readonly Request[];
  horizon?: number;
  maxStates?: number;
  planner?: "exact" | "beam";
  beamWidth?: number;
}

export type AllocationResult =
  | { state: RoutingState; status: "reserved"; selectedId: string; decision: Selection }
  | { state: RoutingState; status: "waiting"; selectedId: null; decision: Selection }
  | { state: RoutingState; status: "already_reserved"; selectedId: string; decision: null };

export interface UsageSnapshotInput {
  subscriptions: readonly Subscription[];
  observedAt: number;
  expectedRevision: number;
  includedCharges?: { session?: readonly string[]; weekly?: readonly string[] };
}

export function estimateAgentUnits(history: readonly number[], options?: CostEstimatorOptions): CostEstimate;
export function createRoutingState(input: { subscriptions: readonly Subscription[]; ledger?: Ledger; observedAt?: number }): RoutingState;
export function allocateAgent(state: RoutingState, input: AllocationInput): AllocationResult;
export function applyUsageSnapshot(state: RoutingState, input: UsageSnapshotInput): RoutingState;

export interface FreeTierObservation {
  atMs: number;
  outcome: "free_success" | "free_limit" | "paid_success" | "error";
}

export interface FreeTierStanding {
  availability: "available" | "exhausted" | "unknown";
  observedAtMs: number | null;
  fresh: boolean;
  reason: "unread" | "stale" | "uncalibrated" | "limit" | "probe_error";
  usable: false;
  headroomPercent: null;
  resetsAtMs: null;
  recoveryInterval: { afterMs: number; byMs: number; widthMs: number } | null;
}

export function assessFreeTier(input: {
  observations: readonly FreeTierObservation[];
  nowMs: number;
  maxAgeMs?: number;
}): FreeTierStanding;

export interface QuotaWindow {
  /** Window name, unique within its account, such as `five_hour` or `weekly_all`. */
  name: string;
  /** Optional class such as `5h`, `weekly` or `monthly`; weekly and monthly windows drive ranking. */
  label?: string;
  usedPercent: number | null;
  /** ISO 8601 time the reading was taken. */
  observedAt: string | null;
  /** Newest supporting observation when `observedAt` is the oldest of several; checked for future skew. */
  latestObservedAt?: string | null;
  /** ISO 8601 time the window refills. May be null for an unused window with a known duration. */
  resetsAt: string | null;
  durationHours?: number;
  burnPercentPerHour?: number | null;
}

export interface QuotaAccount {
  id: string;
  provider: string;
  scope: string;
  status: "ok" | "unavailable" | "partial";
  windows: readonly QuotaWindow[];
}

export interface ResetOffer {
  id: string;
  accountId: string;
  expiresAt: string;
  /** Exact quota window names. Omit or leave empty for a full reset. */
  windows?: readonly string[];
  redeemedAt?: string | null;
}

export interface ResetRecommendation {
  offerId: string;
  accountId: string;
  provider: string;
  expiresAt: string;
  reason: "ordinary-quota-exhausted" | "expiring-reset-adds-weekly-capacity";
}

export interface HeadroomOptions {
  nowMs?: number;
  maxAgeMs?: number;
  /** Fixed reserve override. By default the reserve tapers with time to reset when the duration is known. */
  reservePercent?: number;
  /** When false, an account at or below the reserve stays usable in the `reserve` tier. Default true. */
  strictReserve?: boolean;
  accountIds?: readonly string[];
  resetOffers?: readonly ResetOffer[];
}

export type ReadingStatus = "ok" | "unavailable" | "unknown" | "stale" | "reset-unobserved";

export interface WindowHeadroom extends QuotaWindow {
  status: ReadingStatus;
  remainingPercent: number | null;
  availablePercent: number;
  projectedUnusedPercent: number | null;
  burnBasis: "measured" | "window-average" | null;
}

export interface AccountHeadroom {
  id: string;
  provider: string;
  scope: string;
  status: ReadingStatus | "partial" | "exhausted" | "reserve";
  usable: boolean;
  tier: "normal" | "reserve";
  remainingPercent: number | null;
  availablePercent: number;
  score: number;
  windows: WindowHeadroom[];
}

export interface HeadroomReport {
  calculatedAt: string;
  /** Fixed override when supplied, otherwise the 10% fallback for windows without a known duration. */
  reservePercent: number;
  accounts: AccountHeadroom[];
  resetRecommendations?: ResetRecommendation[];
}

export function durationHours(name: string, label?: string): number | undefined;
export function accountsFromQuotaReport(report: unknown): QuotaAccount[];
export function readQuotaInput(input: unknown): QuotaAccount[];
export function calculateHeadroom(accounts: readonly QuotaAccount[], options?: HeadroomOptions): HeadroomReport;
export function rankAccounts(
  accounts: readonly AccountHeadroom[],
  options?: { preferred?: string; deprioritize?: readonly string[] }
): AccountHeadroom[];
