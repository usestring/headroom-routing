#!/usr/bin/env node
// Generates the demand/plan conformance fixtures from the JavaScript reference in src/.
// Run `node conformance/plan/generate.mjs` after changing the reference or a case here;
// tests/fixtures.test.mjs fails until the checked-in files match. See README.md.
import { AssertionError } from "node:assert";
import { writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { SESSION_MINUTES, WEEK_MINUTES, compareScores, selectSubscription } from "../../src/model.mjs";
import { acknowledgeCharges, completeAgent, emptyLedger, projectedSpend, recordSpend, reserveAgent,
  reviseFutureSpend } from "../../src/reservations.mjs";
import { allocateAgent, applyUsageSnapshot, createRoutingState } from "../../src/allocation.mjs";
import { estimateAgentUnits } from "../../src/cost.mjs";

const GENERATED = "node conformance/plan/generate.mjs; do not edit by hand";
const WINDOWS = { session: { kind: "burst", length: SESSION_MINUTES }, weekly: { kind: "budget", length: WEEK_MINUTES } };

const plain = (value) => JSON.parse(JSON.stringify(value));

// Only the reference's own validation becomes an error fixture; any other exception is a bug in a case.
function outcome(run) {
  try {
    return plain(run());
  } catch (error) {
    if (error instanceof AssertionError) return { error: error.message };
    throw error;
  }
}

const ledgerOps = {
  reserve: (ledger, input) => ({ ledger: reserveAgent(ledger, input) }),
  recordSpend: (ledger, input) => ({ ledger: recordSpend(ledger, input) }),
  revise: (ledger, input) => ({ ledger: reviseFutureSpend(ledger, input.agentId, input.futureUnits) }),
  complete: (ledger, input) => ({ ledger: completeAgent(ledger, input.agentId) }),
  acknowledge: (ledger, input) => ({ ledger: acknowledgeCharges(acknowledgeCharges(ledger, input.session ?? [], "session"),
    input.weekly ?? [], "weekly") }),
  projectedSpend: (ledger, input) => projectedSpend(ledger, input.subscription)
};

// A caller writes a ledger operation through the same compare-and-swap as an allocation.
const viaState = (operation) => (state, input) => ({ state: { ...state,
  ledger: operation(state.ledger, input).ledger, revision: state.revision + 1 } });

const allocationOps = {
  create: (_, input) => ({ state: createRoutingState(input) }),
  allocate: (state, input) => {
    const result = allocateAgent(state, input);
    return { status: result.status, selectedId: result.selectedId, decision: result.decision, state: result.state };
  },
  snapshot: (state, input) => ({ state: applyUsageSnapshot(state, input) }),
  recordSpend: viaState(ledgerOps.recordSpend),
  complete: viaState(ledgerOps.complete)
};

function runSteps(steps, initial, ops, carried) {
  let current = initial;
  return steps.map(({ op, input }) => {
    if (!Object.hasOwn(ops, op)) throw new Error(`unknown op: ${op}`);
    const want = outcome(() => ops[op](current, input));
    if (want.error == null && want[carried] != null) current = want[carried];
    return { op, input, want };
  });
}

// Each evaluator takes a case's inputs and returns the case with its expectations filled in.
export const evaluate = {
  planner: ({ name, why, input }) => ({ name, why, input, want: outcome(() => selectSubscription(input)) }),
  scores: ({ name, why, a, b }) => ({ name, why, a, b, want: compareScores(a, b) }),
  ledger: ({ name, why, steps }) => ({ name, why, steps: runSteps(steps, emptyLedger(), ledgerOps, "ledger") }),
  allocation: ({ name, why, steps }) => ({ name, why, steps: runSteps(steps, null, allocationOps, "state") }),
  cost: ({ name, why, history, options }) => ({ name, why, history, options,
    want: outcome(() => estimateAgentUnits(history, options)) })
};

// Planner cases. Most restate tests/model, planning, expiration and protected-capacity tests.

const sub = (id, fields = {}) => ({ id, sessionCapacity: 10, sessionRemaining: 10, sessionResetAt: 300,
  weeklyCapacity: 100, weeklyRemaining: 100, weeklyResetAt: 10080, ...fields });
const req = (units = 2, at = 0, fields = {}) => ({ at, units, ...fields });
const plan = (name, why, subscriptions, requests = [req()], extra = {}) => ({ name, why, input: { subscriptions, requests, ...extra } });
const expiring = () => [sub("early", { weeklyRemaining: 8, weeklyResetAt: 60 }), sub("later")];
const reserved = (...agents) => agents.reduce((ledger, [id, subscriptionId, estimatedUnits]) =>
  reserveAgent(ledger, { id, subscriptionId, estimatedUnits }), emptyLedger());

function plannerCases() {
  const cases = [
    plan("one-subscription-with-room", "One subscription with room takes the request.", [sub("only")]),
    plan("ties-break-by-id", "Equal subscriptions break ties by id, not input order.", [sub("b"), sub("a")]),
    plan("earlier-budget-first", "When throughput ties, the budget window that resets first is spent first.", expiring()),
    plan("full-burst-loses", "A full burst window cannot win on budget urgency.",
      [sub("early", { sessionRemaining: 0, weeklyResetAt: 60 }), sub("later")]),
    plan("budget-is-hard-limit", "The budget window is also a hard capacity limit.",
      [sub("early", { weeklyRemaining: 1, weeklyResetAt: 60 }), sub("later")]),
    plan("exact-burst-fit", "A request exactly equal to the burst remaining fits.", [sub("only", { sessionRemaining: 2 })]),
    plan("exact-budget-fit", "A request exactly equal to the budget remaining fits.", [sub("only", { weeklyRemaining: 2 })]),
    plan("one-unit-over", "One unit above the remaining cannot launch.", [sub("only", { sessionRemaining: 1 })]),
    plan("no-subscriptions", "No subscriptions yields no selection and no retry time.", []),
    plan("disabled-ineligible", "A disabled subscription is ineligible.", [sub("a", { enabled: false }), sub("b")]),
    plan("all-disabled", "With every subscription disabled nothing is selected.", [sub("a", { enabled: false })]),
    plan("outage-cannot-win", "A subscription in a known outage cannot take the request.", [sub("a", { availableAt: 30 }), sub("b")]),
    plan("outage-ending-now", "An outage ending now is eligible.", [sub("a", { availableAt: 0 })]),
    plan("allowed-ids-constrain", "A request's allowed ids constrain the selection.", [sub("a"), sub("b")], [req(2, 0, { allowedIds: ["b"] })]),
    plan("empty-allowed-ids", "An empty allowed set admits no subscription, unlike an absent one.", [sub("a")], [req(2, 0, { allowedIds: [] })]),
    plan("budget-reset-at-now", "A budget reset at now replenishes before selection.", [sub("a", { weeklyRemaining: 0, weeklyResetAt: 0 })]),
    plan("burst-reset-at-now", "A burst reset at now replenishes before selection.", [sub("a", { sessionRemaining: 0, sessionResetAt: 0 })]),
    plan("less-burst-pressure", "With the same deadlines, less burst-window pressure wins.", [sub("a", { sessionRemaining: 4 }), sub("b")]),
    plan("larger-plan-absorbs", "At equal normalized usage, the larger burst window absorbs more work.",
      [sub("a", { sessionRemaining: 9 }), sub("b", { sessionCapacity: 20, sessionRemaining: 18 })], [req(1)]),
    plan("imminent-burst-reset", "An imminent burst reset makes a short burst cheap.", [sub("a", { sessionRemaining: 4, sessionResetAt: 1 }), sub("b")]),
    plan("protect-pinned-future", "Capacity a future pinned request needs is protected.", expiring(), [req(), req(8, 30, { allowedIds: ["early"] })]),
    plan("preserve-large-job-fit", "A future large request's fit outranks earlier budget expiry; greedy earliest-expiry would block it.",
      [sub("large", { weeklyResetAt: 60 }), sub("small", { sessionRemaining: 4 })], [req(4), req(10, 1)]),
    plan("budget-exhaustion-strands", "Exhausting a budget window must not strand a future pinned request.",
      [sub("a", { weeklyRemaining: 4, weeklyResetAt: 60 }), sub("b")], [req(4), req(4, 1, { allowedIds: ["a"] })]),
    plan("future-burst-reset-restores", "A future burst reset restores the ability to serve.",
      [sub("a", { sessionResetAt: 1, weeklyResetAt: 60 }), sub("b")], [req(4), req(10, 1, { allowedIds: ["a"] })]),
    plan("future-budget-reset-restores", "A future budget reset restores the ability to serve.",
      [sub("a", { sessionCapacity: 20, sessionRemaining: 20, weeklyRemaining: 4, weeklyResetAt: 1 }), sub("b")],
      [req(4), req(4, 1, { allowedIds: ["a"] })]),
    plan("budget-burn-over-smoothing", "Budget burn takes precedence over burst smoothing when throughput ties.",
      [sub("early", { sessionRemaining: 3, weeklyRemaining: 3, weeklyResetAt: 60 }), sub("later")]),
    plan("burst-buffer-excludes-fit", "A burst buffer excludes an otherwise exact fit.", [sub("a", { sessionRemaining: 2, sessionBuffer: 1 }), sub("b")]),
    plan("burst-buffer-boundary", "A burst buffer allows a fit up to the protected boundary.", [sub("a", { sessionRemaining: 3, sessionBuffer: 1 })]),
    plan("budget-buffer-binds", "A budget buffer also binds.", [sub("a", { weeklyRemaining: 2, weeklyBuffer: 1 }), sub("b")]),
    plan("request-too-large", "A request larger than every window has no plan and no retry time.", [sub("a"), sub("b")], [req(11)]),
    plan("simultaneous-spread", "Simultaneous requests spread across identical subscriptions.", [sub("a"), sub("b")], [req(), req(), req(), req()]),
    plan("unavoidable-block", "Blocking is counted when aggregate burst capacity is insufficient.", [sub("a"), sub("b")], [req(10), req(10), req(10)]),
    plan("indivisible-request", "Aggregate room does not make an indivisible request fit; retry at the next burst reset.",
      [sub("a", { sessionRemaining: 6 }), sub("b", { sessionRemaining: 6 })], [req(7)]),
    plan("retry-earliest-joint", "The retry time is the earliest moment both windows of some subscription fit.",
      [sub("a", { sessionRemaining: 0, sessionResetAt: 10, weeklyRemaining: 0, weeklyResetAt: 60 }), sub("b", { sessionRemaining: 0, sessionResetAt: 20 })]),
    plan("retry-waits-for-both", "A subscription out of both windows retries when both have reset.",
      [sub("a", { sessionRemaining: 0, sessionResetAt: 10, weeklyRemaining: 0, weeklyResetAt: 60 })]),
    plan("outage-in-retry", "An outage's end is a retry time.", [sub("a", { availableAt: 45 })]),
    plan("reset-before-arrival", "A reset at a future arrival happens before that request is placed.",
      [sub("a", { sessionResetAt: 10 })], [req(10), req(10, 10)]),
    plan("waste-in-units", "Budget waste is measured in work units, not shares.",
      [sub("a", { weeklyCapacity: 20, weeklyRemaining: 20 }), sub("b")], [req(2)]),
    plan("early-reset-future-work", "Future work after an early reset still favours spending the earlier quota.",
      expiring(), [req(2), req(6, 70, { allowedIds: ["later"] })]),
    plan("reservation-changes-decision", "A launch reservation changes the next decision before the snapshot changes.",
      [sub("a"), sub("b")], [req(6)], { ledger: reserved(["first", "a", 6]) }),
    plan("stale-snapshot-three-reserved", "Half the burst left with a buffer admits a fourth ten-unit agent.",
      [sub("a", { sessionCapacity: 100, sessionRemaining: 50, sessionBuffer: 10 })], [req(10)],
      { ledger: reserved(["agent-0", "a", 10], ["agent-1", "a", 10], ["agent-2", "a", 10]) }),
    plan("stale-snapshot-four-reserved", "Four reserved ten-unit agents leave no room for a fifth on a stale snapshot.",
      [sub("a", { sessionCapacity: 100, sessionRemaining: 50, sessionBuffer: 10 })], [req(10)],
      { ledger: reserved(["agent-0", "a", 10], ["agent-1", "a", 10], ["agent-2", "a", 10], ["agent-3", "a", 10]) }),
    plan("reservations-bind-budget", "Reservations constrain the budget window independently.",
      [sub("a", { weeklyRemaining: 4 })], [req(2)], { ledger: reserved(["busy", "a", 3]) }),
    plan("oversubscription-visible", "Oversubscription shows as negative headroom and admits nothing.",
      [sub("a")], [req()], { ledger: reserved(["busy", "a", 12]) }),
    plan("buffer-and-future-survive-reset", "A buffer and ongoing future reservations survive a burst reset, so no retry helps.",
      [sub("a", { sessionRemaining: 7, sessionResetAt: 10, sessionBuffer: 2 })], [req(2)], { ledger: reserved(["idle", "a", 7]) }),
    plan("unreachable-budget-expires", "Budget capacity unreachable through the burst window is allowed to expire.",
      [sub("a", { sessionRemaining: 2, weeklyRemaining: 8, weeklyResetAt: 60 })], [req(2), req(2, 1)]),
    plan("unused-budget-buffer-expires", "An unused budget buffer counts as expired quota.", [sub("a", { weeklyBuffer: 10 })]),
    plan("forecast-alone", "Without a forecast the first subscription by id wins.",
      [sub("a", { sessionCapacity: 2, sessionRemaining: 2 }), sub("b", { sessionCapacity: 2, sessionRemaining: 2 })], [req(2)]),
    plan("forecast-changes-route", "The same snapshot routes differently when the forecast pins later work.",
      [sub("a", { sessionCapacity: 2, sessionRemaining: 2 }), sub("b", { sessionCapacity: 2, sessionRemaining: 2 })],
      [req(2), req(2, 1, { allowedIds: ["a"] })]),
    plan("capacity-scaling-base", "Baseline for the capacity-scaling pair.", [sub("a", { sessionRemaining: 4 }), sub("b")], [req(2), req(3, 5)]),
    plan("capacity-scaling-tenfold", "Scaling every capacity and request tenfold keeps the plan.",
      [sub("a", { sessionCapacity: 100, sessionRemaining: 40, weeklyCapacity: 1000, weeklyRemaining: 1000 }),
        sub("b", { sessionCapacity: 100, sessionRemaining: 100, weeklyCapacity: 1000, weeklyRemaining: 1000 })], [req(20), req(30, 5)]),
    plan("acknowledged-spend-not-double-counted", "Spend a snapshot already includes is not subtracted again.",
      [sub("a", { sessionCapacity: 100, sessionRemaining: 45, weeklyCapacity: 1000, weeklyRemaining: 495, sessionBuffer: 10 })],
      [req(1)], { ledger: acknowledgeCharges(acknowledgeCharges(recordSpend(reserved(["agent", "a", 20]), { id: "charge",
        agentId: "agent", spentUnits: 5, sessionResetAt: 300, weeklyResetAt: 10080 }), ["charge"], "session"), ["charge"], "weekly") }),
    plan("unacknowledged-spend-counted", "Spend a snapshot does not yet include is subtracted once per window.",
      [sub("a", { sessionCapacity: 100, sessionRemaining: 50, weeklyCapacity: 1000, weeklyRemaining: 500, sessionBuffer: 10 })],
      [req(1)], { ledger: recordSpend(reserved(["agent", "a", 20]), { id: "charge", agentId: "agent", spentUnits: 5,
        sessionResetAt: 300, weeklyResetAt: 10080 }) }),
    plan("pending-spend-from-old-window-dropped", "Unacknowledged spend against an earlier reset no longer reduces headroom.",
      [sub("a", { sessionCapacity: 100, sessionRemaining: 50, sessionResetAt: 290, weeklyCapacity: 1000, weeklyRemaining: 500 })],
      [req(1)], { ledger: recordSpend(reserved(["agent", "a", 20]), { id: "charge", agentId: "agent", spentUnits: 5,
        sessionResetAt: 280, weeklyResetAt: 10080 }) })
  ];

  for (const [index, order] of [["c", "a", "b"], ["b", "a", "c"], ["a", "b", "c"]].entries()) {
    cases.push(plan(`permutation-${index + 1}`, "Input order cannot change the selection or plan.",
      order.map((id) => sub(id)), [req(2), req(3, 5), req(4, 10)]));
  }

  // Delayed spend.
  const earlyLater = () => [sub("early", { sessionRemaining: 4, weeklyResetAt: 10 }), sub("later")];
  cases.push(
    plan("immediate-spend-burns-old-budget", "Immediate spend burns the budget that resets first.", earlyLater(), [req(2)]),
    plan("spend-after-reset-misses-old-budget", "Spend expected after a budget reset cannot burn the old quota.",
      earlyLater(), [req(2, 0, { spendAt: 20 })]),
    plan("spend-before-reset-burns-old-budget", "Spend expected before a budget reset burns the old quota.",
      earlyLater(), [req(2, 0, { spendAt: 9 })]),
    plan("spend-at-reset-is-renewed", "Spend exactly at a budget reset belongs to the renewed quota.",
      [sub("a", { weeklyResetAt: 10 })], [req(2, 0, { spendAt: 10 })], { horizon: 10 }),
    plan("commitments-survive-burst-reset", "Unspent commitments survive a burst reset and constrain later placements.",
      [sub("a", { sessionResetAt: 2 }), sub("b")], [req(10, 0, { spendAt: 4, allowedIds: ["a"] }), req(10, 3)]),
    plan("settlement-no-spare", "Settling a reservation does not create spare capacity.",
      [sub("a", { sessionResetAt: 2 })], [req(10, 0, { spendAt: 3 }), req(1, 3)]),
    plan("reset-after-settlement", "A reset after settlement releases the settled cost.",
      [sub("a", { sessionResetAt: 3 })], [req(10, 0, { spendAt: 2 }), req(10, 3)]),
    plan("simultaneous-resets", "Both windows keep a commitment through simultaneous resets.",
      [sub("a", { sessionResetAt: 2, weeklyResetAt: 2, weeklyCapacity: 10, weeklyRemaining: 10 })],
      [req(10, 0, { spendAt: 5 }), req(1, 3)], { horizon: 6 }),
    plan("spend-beyond-horizon", "Spend beyond the horizon is still held, and the held budget counts as unused.",
      [sub("a", { weeklyResetAt: 10 })], [req(2, 0, { spendAt: 20 })], { horizon: 10 }),
    plan("settle-out-of-order", "Commitments can settle out of admission order.",
      [sub("a", { sessionResetAt: 3 })], [req(4, 0, { spendAt: 5 }), req(4, 1, { spendAt: 2 }), req(6, 4)])
  );

  // Beam search.
  const eight = Array.from({ length: 8 }, (_, i) => sub(String(i).padStart(2, "0"), {
    sessionCapacity: 100, sessionRemaining: 100, sessionBuffer: 10, weeklyCapacity: 1000, weeklyRemaining: 1000 }));
  cases.push(plan("beam-fifty-requests", "A width-four beam spreads 50 simultaneous requests evenly over 8 subscriptions and reports pruning.",
    eight, Array.from({ length: 50 }, () => req(10, 0, { spendAt: 60 })), { planner: "beam", beamWidth: 4 }));
  const reorder = [req(3, 0, { spendAt: 4 }), req(3, 1), req(3, 2), req(3, 3)];
  cases.push(
    plan("beam-reorder-forward", "Beam pruning is deterministic under input order.", [sub("a"), sub("b"), sub("c")], reorder,
      { planner: "beam", beamWidth: 1 }),
    plan("beam-reorder-reversed", "Beam pruning is deterministic under input order.", [sub("c"), sub("b"), sub("a")], reorder,
      { planner: "beam", beamWidth: 1 }),
    plan("beam-holds-oversized", "The beam planner holds requests that cannot fit.", [sub("a")], [req(11), req(11, 1)], { planner: "beam" })
  );
  const pinned = [sub("a", { weeklyResetAt: 60 }), sub("b", { weeklyResetAt: 80 }), sub("c", { sessionCapacity: 6, sessionRemaining: 6 })];
  const pinnedRequests = [req(1, 0, { allowedIds: ["c"] }), req(4, 1), req(10, 2, { allowedIds: ["a"] }), req(10, 3, { allowedIds: ["b"] })];
  cases.push(
    plan("pinned-work-exact", "The exact planner keeps room for future pinned work.", pinned, pinnedRequests),
    plan("pinned-work-narrow-beam", "A width-one beam loses future pinned work and reports the approximation.", pinned, pinnedRequests,
      { planner: "beam", beamWidth: 1 })
  );

  // Fixed expiration and protected capacity, under both planners.
  for (const planner of ["exact", "beam"]) {
    const options = { planner };
    cases.push(
      plan(`${planner}-expiry-makes-urgent`, "A fixed expiration makes otherwise identical quota more urgent.",
        [sub("later"), sub("z-expiring", { expiresAt: 10 })], [req()], options),
      plan(`${planner}-expiry-blocks-admission`, "Expiration prevents admission even when resets fall at the deadline.",
        [sub("a", { expiresAt: 10, sessionResetAt: 10, weeklyResetAt: 10 })], [req(), req(2, 10)], { ...options, horizon: 20 }),
      plan(`${planner}-reset-before-expiry`, "A recurring reset before expiration still replenishes.",
        [sub("a", { expiresAt: 20, sessionResetAt: 5, weeklyResetAt: 5 })], [req(10), req(10, 5), req(2, 20)], { ...options, horizon: 30 })
    );
    const guarded = sub("a", { weeklyCapacity: 20, weeklyRemaining: 20, sessionBuffer: 1, sessionReserve: 3, weeklyBuffer: 2, weeklyReserve: 4 });
    const weekly = sub("a", { weeklyCapacity: 20, weeklyRemaining: 5, weeklyReserve: 4, weeklyBuffer: 1 });
    for (const [name, why, subscription, request] of [
      ["ordinary-to-boundary", "Ordinary work fits up to the protected boundary.", guarded, req(6)],
      ["ordinary-past-boundary", "Ordinary work past the protected boundary is held with no retry.", guarded, req(7)],
      ["sensitive-to-buffer", "Work allowed the reserve fits up to the buffer.", guarded, req(9, 0, { useReservedCapacity: true })],
      ["sensitive-past-buffer", "Work allowed the reserve still keeps the buffer.", guarded, req(10, 0, { useReservedCapacity: true })],
      ["budget-reserve-holds", "The budget reserve holds ordinary work.", weekly, req(1)],
      ["budget-reserve-sensitive", "Work allowed the reserve spends the budget reserve.", weekly, req(4, 0, { useReservedCapacity: true })],
      ["budget-reserve-buffer", "Work allowed the reserve keeps the budget buffer.", weekly, req(5, 0, { useReservedCapacity: true })]
    ]) cases.push(plan(`${planner}-${name}`, why, [subscription], [request], options));
    cases.push(
      plan(`${planner}-protected-units-expire`, "Protected units that go unused are real expiry waste.",
        [sub("a", { weeklyCapacity: 10, weeklyRemaining: 10, weeklyReserve: 4, weeklyResetAt: 10 })],
        [req(6), req(1, 1), req(3, 2, { useReservedCapacity: true })], options),
      plan(`${planner}-reset-restores-floor`, "Resets restore the protected floor while delayed commitments still bind.",
        [sub("a", { sessionReserve: 4, weeklyReserve: 4, sessionResetAt: 2, weeklyCapacity: 10, weeklyRemaining: 10, weeklyResetAt: 2 })],
        [req(6, 0, { spendAt: 4 }), req(1, 3), req(4, 3, { useReservedCapacity: true })], { ...options, horizon: 5 })
    );
  }
  cases.push(
    plan("retry-includes-floor", "The retry time accounts for the protected floor in both renewed windows.",
      [sub("a", { weeklyCapacity: 20, sessionRemaining: 2, sessionReserve: 2, sessionResetAt: 3, weeklyRemaining: 2, weeklyReserve: 3, weeklyResetAt: 5 })],
      [req(2)]),
    plan("reserve-fills-window", "A reserve as large as the window leaves ordinary work no retry time.", [sub("a", { sessionReserve: 10 })], [req(1)])
  );
  for (const spendAt of [9, 10, 11]) {
    cases.push(plan(`spend-vs-expiry-${spendAt}`, "Expected spend must happen strictly before a fixed expiration.",
      [sub("a", { expiresAt: 10 })], [req(2, 0, { spendAt })]));
  }
  for (const expiresAt of [0, 9, 10]) {
    cases.push(plan(`expired-at-${expiresAt}`, "An expired subscription has no headroom and no retry time.",
      [sub("a", { expiresAt })], [req(2, 10)], { now: 10 }));
  }
  for (const expiresAt of [9, 10, 11]) {
    cases.push(plan(`retry-vs-expiry-${expiresAt}`, "A retry can use only a reset strictly before expiration.",
      [sub("a", { expiresAt, sessionRemaining: 0, sessionResetAt: 10 })]));
  }
  cases.push(plan("horizon-ends-at-expiry", "A horizon may end at an expiration before the next budget reset.",
    [sub("a", { expiresAt: 10 })], [req()], { horizon: 10 }));

  // Inputs the reference rejects. Only inputs a typed port can also express are listed.
  const many = Array.from({ length: 101 }, () => req(1));
  for (const [name, why, subscriptions, requests, extra] of [
    ["reject-negative-now", "The clock cannot be negative.", [sub("a")], [req(2, -1)], { now: -1 }],
    ["reject-past-reset", "A snapshot whose reset is already past needs a refresh.", [sub("a", { sessionResetAt: -1 })]],
    ["reject-reset-beyond-window", "A next reset further away than its window's length is invalid.", [sub("a", { sessionResetAt: 301 })]],
    ["reject-duplicate-ids", "Subscription ids must be unique.", [sub("a"), sub("a")]],
    ["reject-negative-remaining", "A negative remaining is rejected as a raw snapshot.", [sub("a", { weeklyRemaining: -1 })]],
    ["reject-remaining-over-capacity", "A remaining above capacity is rejected.", [sub("a", { weeklyRemaining: 101 })]],
    ["reject-zero-capacity", "A window needs a positive capacity.", [sub("a", { sessionCapacity: 0, sessionRemaining: 0 })]],
    ["reject-capacity-bound", "Capacities above one million units exceed the model's numeric bound.",
      [sub("a", { weeklyCapacity: 1_000_001, weeklyRemaining: 0 })]],
    ["reject-buffer-at-capacity", "A buffer must stay below capacity.", [sub("a", { sessionBuffer: 10 })]],
    ["reject-negative-reserve", "A reserve cannot be negative.", [sub("a", { sessionReserve: -1 })]],
    ["reject-reserve-and-buffer", "Reserve and buffer together cannot exceed capacity.", [sub("a", { sessionReserve: 10, sessionBuffer: 1 })]],
    ["reject-negative-expiry", "An expiration is a minute on the clock.", [sub("a", { expiresAt: -1 })]],
    ["reject-unbounded-outage", "An outage longer than the budget window is rejected.", [sub("a", { availableAt: Number.MAX_SAFE_INTEGER })]],
    ["reject-zero-units", "A zero-cost request is rejected.", [sub("a")], [req(0)]],
    ["reject-no-requests", "At least one request is required.", [sub("a")], []],
    ["reject-too-many-requests", "At most 100 requests are planned.", [sub("a")], many],
    ["reject-first-not-now", "The first request is the current one and arrives now.", [sub("a")], [req(2, 5)]],
    ["reject-out-of-order", "Forecast requests must be in time order.", [sub("a")], [req(), req(2, 10), req(2, 5)]],
    ["reject-request-at-horizon", "A request must arrive before the horizon.", [sub("a")], [req(), req(2, 10080)]],
    ["reject-spend-before-admission", "Expected spend cannot precede admission.", [sub("a")], [req(1, 0, { spendAt: -1 })]],
    ["reject-spend-beyond-week", "Expected spend cannot be more than one budget window away.", [sub("a")], [req(1, 0, { spendAt: 10081 })]],
    ["reject-unknown-allowed-id", "Allowed ids must name known subscriptions.", [sub("a")], [req(2, 0, { allowedIds: ["missing"] })]],
    ["reject-horizon-hides-reset", "The horizon must cover each subscription's next budget reset.", [sub("a")], [req()], { horizon: 60 }],
    ["reject-horizon-before-expiry", "The horizon must reach at least an expiration that precedes the reset.",
      [sub("a", { expiresAt: 10 })], [req()], { horizon: 9 }],
    ["reject-horizon-beyond-week", "The horizon cannot exceed one budget window.", [sub("a")], [req()], { horizon: 10081 }],
    ["reject-search-budget", "Too small a search budget fails explicitly.", [sub("a"), sub("b")], [req(), req()], { maxStates: 1 }],
    ["reject-unknown-planner", "Only the exact and beam planners exist.", [sub("a")], [req(1)], { planner: "random" }],
    ["reject-wide-beam", "The beam width is at most 256.", [sub("a")], [req(1)], { beamWidth: 257 }],
    ["reject-foreign-reservation", "A ledger reservation must name a known subscription.", [sub("a")], [req()],
      { ledger: reserved(["x", "b", 2]) }]
  ]) cases.push(plan(name, why, subscriptions, requests, extra));
  return cases;
}

// Seeded fleets cover combinations the named cases do not: buffers, reserves, outages,
// disabled accounts, expirations, delayed spend, pinned requests and a pre-filled ledger together.
function seededCases(count, seed) {
  let state = seed;
  const draw = (limit) => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return Math.floor(state / 2 ** 32 * limit);
  };
  const cases = [];
  for (let fleet = 0; fleet < count; fleet++) {
    const subscriptions = ["a", "b", "c"].map((id, i) => {
      const sessionCapacity = 4 + draw(5);
      const weeklyCapacity = 8 + draw(8);
      const entry = sub(id, {
        sessionCapacity, sessionRemaining: draw(6) === 0 ? 0 : sessionCapacity - draw(Math.ceil(sessionCapacity / 2) + 1),
        sessionResetAt: 1 + draw(5), weeklyCapacity, weeklyRemaining: weeklyCapacity - draw(weeklyCapacity - 2),
        weeklyResetAt: [6, 8, 10][i] - draw(3)
      });
      if (draw(4) === 0) entry.sessionBuffer = 1;
      if (draw(4) === 0) entry.weeklyBuffer = 1;
      if (draw(4) === 0) entry.sessionReserve = 1 + draw(2);
      if (draw(4) === 0) entry.weeklyReserve = 1 + draw(2);
      if (draw(4) === 0) entry.expiresAt = 4 + draw(6);
      if (draw(6) === 0) entry.availableAt = 1 + draw(3);
      if (draw(12) === 0) entry.enabled = false;
      return entry;
    });
    let at = 0;
    const requests = Array.from({ length: 5 }, (_, i) => {
      if (i > 0) at += draw(3);
      const request = req(1 + draw(3), at);
      if (draw(2) === 0) request.spendAt = at + draw(10 - at);
      if (draw(4) === 0) request.allowedIds = [["a", "b", "c"][draw(3)]];
      if (draw(4) === 0) request.useReservedCapacity = true;
      return request;
    });
    let ledger = emptyLedger();
    if (draw(2) === 0) {
      const target = subscriptions[draw(3)];
      ledger = reserveAgent(ledger, { id: "running", subscriptionId: target.id, estimatedUnits: 1 + draw(3) });
      if (draw(2) === 0) {
        ledger = recordSpend(ledger, { id: "spent", agentId: "running", spentUnits: 1 + draw(2),
          sessionResetAt: target.sessionResetAt, weeklyResetAt: draw(2) === 0 ? target.weeklyResetAt : 0 });
      }
    }
    const extra = { horizon: 10, ...(ledger.agents.length ? { ledger } : {}) };
    for (const [label, options] of [["exact", {}], ["wide-beam", { planner: "beam", beamWidth: 256 }],
      ["narrow-beam", { planner: "beam", beamWidth: 1 }]]) {
      cases.push(plan(`fleet-${String(fleet).padStart(2, "0")}-${label}`, `Seeded fleet ${fleet} under the ${label.replace("-", " ")} planner.`,
        subscriptions, requests, { ...extra, ...options }));
    }
  }
  return cases;
}

// Score order.

const score = (blockedRequests, expiredWeeklyUnits, earlyExpiryUnitMinutes, sessionExposure, admissionPressure) =>
  ({ blockedRequests, expiredWeeklyUnits, earlyExpiryUnitMinutes, sessionExposure, admissionPressure });

function scoreCases() {
  return [
    ["equal", "Equal scores compare equal.", score(1, 2, 3, 4.5, 6.5), score(1, 2, 3, 4.5, 6.5)],
    ["blocked-dominates", "One predicted block cannot be bought off with less waste or pressure.", score(0, 100, 100, 100, 100), score(1, 0, 0, 0, 0)],
    ["waste-before-lateness", "Expired budget units outrank how late quota expires.", score(0, 1, 0, 0, 0), score(0, 0, 999, 999, 999)],
    ["lateness-before-exposure", "Early-expiry unit-minutes outrank burst exposure.", score(0, 0, 2, 0, 0), score(0, 0, 1, 999, 999)],
    ["exposure-before-pressure", "Burst exposure outranks admission pressure.", score(0, 0, 0, 1, 0), score(0, 0, 0, 0.5, 999)],
    ["pressure-last", "Admission pressure decides the remaining ties.", score(0, 0, 0, 1, 0.25), score(0, 0, 0, 1, 0.5)],
    ["exposure-within-tolerance", "Exposures within 1e-9 tie and fall through to pressure.", score(0, 0, 0, 1 + 5e-10, 2), score(0, 0, 0, 1, 1)],
    ["exposure-beyond-tolerance", "Exposures further apart than 1e-9 decide.", score(0, 0, 0, 1 + 1e-8, 1), score(0, 0, 0, 1, 2)],
    ["pressure-within-tolerance", "Pressures within 1e-9 tie.", score(0, 0, 0, 1, 3 + 5e-10), score(0, 0, 0, 1, 3)],
    ["integers-have-no-tolerance", "Integer fields differing by one decide.", score(0, 3, 0, 0, 0), score(0, 2, 0, 0, 0)]
  ].map(([name, why, a, b]) => ({ name, why, a, b }));
}

// Ledger cases, restating tests/reservations.test.mjs as operation sequences.

const ledgerSubscription = { id: "a", sessionCapacity: 100, sessionRemaining: 50, sessionResetAt: 300,
  weeklyCapacity: 1000, weeklyRemaining: 500, weeklyResetAt: 10080, sessionBuffer: 10 };
const launch = (fields = {}) => ({ op: "reserve", input: { id: "agent", subscriptionId: "a", estimatedUnits: 20, ...fields } });
const charge = (fields = {}) => ({ op: "recordSpend", input: { id: "charge", agentId: "agent", spentUnits: 5,
  sessionResetAt: 300, weeklyResetAt: 10080, ...fields } });
const project = (fields = {}) => ({ op: "projectedSpend", input: { subscription: { ...ledgerSubscription, ...fields } } });
const ack = (session, weekly) => ({ op: "acknowledge", input: { ...(session ? { session } : {}), ...(weekly ? { weekly } : {}) } });
const complete = (agentId = "agent") => ({ op: "complete", input: { agentId } });
const revise = (futureUnits, agentId = "agent") => ({ op: "revise", input: { agentId, futureUnits } });

function ledgerCases() {
  return [
    ["idle-agent-reserves-estimate", "An idle agent reserves its whole estimate.", [launch(), project()]],
    ["spend-moves-to-unreported", "Local spend moves future reserve into unreported spend.", [launch(), charge(), project()]],
    ["windows-acknowledge-independently", "One report can acknowledge the burst window alone.", [launch(), charge(), ack(["charge"]), project()]],
    ["both-windows-acknowledged", "Spend both windows include is no longer pending.", [launch(), charge(), ack(["charge"], ["charge"]), project()]],
    ["completion-retains-spent", "Completion releases future work but keeps spent, unreported charges.", [launch(), charge(), complete(), project()]],
    ["completed-reconciled", "A completed agent is fully reconciled once both windows include its spend.",
      [launch(), charge(), complete(), ack(["charge"], ["charge"]), project()]],
    ["cancellation-releases", "Completion before any spend releases the estimate.", [launch(), complete(), project()]],
    ["burst-reset-drops-old-spend", "A burst reset drops old unreported burst spend but keeps future work and budget spend.",
      [launch(), charge(), project({ sessionResetAt: 600 })]],
    ["budget-reset-drops-old-spend", "A budget reset drops old budget spend but keeps future work and burst spend.",
      [launch(), charge(), project({ weeklyResetAt: 20160 })]],
    ["both-resets-keep-future", "After both resets only future work remains.", [launch(), charge(), project({ sessionResetAt: 600, weeklyResetAt: 20160 })]],
    ["overspend-is-debt", "Spending above the estimate immediately increases debt.", [launch(), charge({ spentUnits: 25 }), project()]],
    ["revise-up", "A revised estimate can raise the future reservation.", [launch(), charge(), revise(30), project()]],
    ["revise-down", "A revised estimate can lower the future reservation.", [launch(), charge(), revise(2), project()]],
    ["launch-retry-idempotent", "A launch retry with the same values changes nothing.", [launch(), launch()]],
    ["launch-retry-after-spend", "A launch retry after spend cannot recreate the original reserve.", [launch(), charge(), launch(), project()]],
    ["spend-retry-idempotent", "A spend retry with the same values changes nothing.", [launch(), charge(), charge()]],
    ["spend-retry-after-ack", "A spend retry after acknowledgment cannot recreate unreported debt.", [launch(), charge(), ack(["charge"]), charge(), project()]],
    ["spend-retry-after-completion", "A spend retry after completion is still idempotent.", [launch(), charge(), complete(), charge()]],
    ["report-retry-idempotent", "A repeated acknowledgment changes nothing.", [launch(), charge(), ack(["charge"]), ack(["charge"])]],
    ["other-subscription-unaffected", "One subscription's reservations do not affect another.", [launch(), project({ id: "b" })]],
    ["agents-accumulate", "Several idle agents accumulate reservations.", [launch(), launch({ id: "second", estimatedUnits: 10 }), project()]],
    ["reject-conflicting-launch", "A launch retry with a different estimate is rejected.", [launch(), launch({ estimatedUnits: 30 })]],
    ["reject-launch-other-subscription", "A launch retry on a different subscription is rejected.", [launch(), launch({ subscriptionId: "b" })]],
    ["reject-conflicting-spend", "A spend retry with different units is rejected.", [launch(), charge(), charge({ spentUnits: 6 })]],
    ["reject-spend-other-reset", "A spend retry with a different reset is rejected.", [launch(), charge(), charge({ sessionResetAt: 600 })]],
    ["reject-unknown-charge-ack", "Acknowledging an unknown charge is rejected.", [launch(), ack(["unknown"])]],
    ["reject-unknown-agent-spend", "Spend for an unknown agent is rejected.", [charge()]],
    ["reject-negative-revision", "A negative future estimate is rejected.", [launch(), revise(-1)]],
    ["reject-revise-completed", "A completed agent cannot be revised.", [launch(), complete(), revise(5)]],
    ["reject-spend-after-completion", "A completed agent cannot accrue new spend.", [launch(), complete(), charge()]],
    ["reject-complete-unknown", "Completing an unknown agent is rejected.", [complete("missing")]],
    ["reject-empty-agent-id", "An agent id is required.", [launch({ id: "" })]],
    ["reject-zero-estimate", "An estimate must be at least one unit.", [launch({ estimatedUnits: 0 })]],
    ["reject-zero-spend", "A charge must be at least one unit.", [launch(), charge({ spentUnits: 0 })]],
    ["reject-negative-reset", "A charge's reset is a minute on the clock.", [launch(), charge({ weeklyResetAt: -1 })]]
  ].map(([name, why, steps]) => ({ name, why, steps }));
}

// Allocation cases, restating tests/allocation.test.mjs and the allocator tests elsewhere.

const account = (id = "a", fields = {}) => ({ id, sessionCapacity: 100, sessionRemaining: 50, sessionResetAt: 300,
  sessionBuffer: 10, weeklyCapacity: 1000, weeklyRemaining: 500, weeklyResetAt: 10080, ...fields });
const create = (subscriptions = [account()], fields = {}) => ({ op: "create", input: { subscriptions, ...fields } });
const allocate = (expectedRevision, fields = {}) => ({ op: "allocate",
  input: { id: "agent", at: 0, estimatedUnits: 10, expectedRevision, ...fields } });
const snapshot = (expectedRevision, observedAt, subscriptions = [account()], includedCharges) => ({ op: "snapshot",
  input: { subscriptions, observedAt, expectedRevision, ...(includedCharges ? { includedCharges } : {}) } });
const spend = { op: "recordSpend", input: { id: "charge", agentId: "agent", spentUnits: 5, sessionResetAt: 300, weeklyResetAt: 10080 } };

function allocationCases() {
  const reorderedKeys = Object.fromEntries(Object.entries(account()).reverse());
  const protectedAccount = sub("a", { weeklyCapacity: 20, weeklyRemaining: 20, sessionReserve: 4, sessionBuffer: 1 });
  return [
    ["reserve-in-one-transition", "An allocation returns its selection and reservation as one state transition.", [create(), allocate(0)]],
    ["idle-launches-admit-four", "Repeated idle launches against one reading admit four and then wait.",
      [create(), ...[0, 1, 2, 3, 4, 4].map((revision, i) => allocate(revision, { id: `agent-${i}` }))]],
    ["reject-stale-revision", "A stale revision cannot reserve more work.", [create(), allocate(0), allocate(0, { id: "second" })]],
    ["retry-returns-existing", "A launch retry returns the existing reservation without reserving twice.", [create(), allocate(0), allocate(0)]],
    ["retry-after-newer-report", "An accepted launch stays idempotent after a newer report.",
      [create(), allocate(0), snapshot(1, 10), allocate(0)]],
    ["reject-clock-backwards", "New allocations cannot move the decision clock backwards.",
      [create(), allocate(0, { at: 10 }), allocate(1, { id: "new", at: 5 })]],
    ["delayed-report-keeps-allocation-time", "A newer but delayed report keeps the latest allocation time.",
      [create(), allocate(0, { at: 10 }), snapshot(1, 5), allocate(2, { id: "new", at: 5 })]],
    ["reject-retry-new-estimate", "A retry cannot change the estimated cost.", [create(), allocate(0), allocate(1, { estimatedUnits: 20 })]],
    ["reject-retry-excludes-account", "A retry cannot exclude the reserved subscription.", [create(), allocate(0), allocate(1, { allowedIds: [] })]],
    ["completed-id-cannot-relaunch", "A completed launch id cannot launch a second process.",
      [create(), allocate(0), { op: "complete", input: { agentId: "agent" } }, allocate(2)]],
    ["waiting-then-reserved", "A waiting launch leaves state unchanged and succeeds after a report.",
      [create([account("a", { sessionRemaining: 10 })]), allocate(0), snapshot(0, 1), allocate(1, { at: 1 })]],
    ["allowed-ids-honored", "Allocation honours allowed ids.", [create([account("a"), account("b")]), allocate(0, { allowedIds: ["b"] })]],
    ["forecast-preserves-capacity", "Allocation keeps capacity for forecast demand.",
      [create([account("a", { sessionBuffer: 0, sessionRemaining: 20, weeklyResetAt: 60 }), account("b")]),
        allocate(0, { forecast: [{ at: 1, units: 20, allowedIds: ["a"] }] })]],
    ["remaining-and-debt-update-together", "Reported remaining and acknowledged debt update together.",
      [create(), allocate(0), spend, snapshot(2, 1, [account("a", { sessionRemaining: 45, weeklyRemaining: 495 })],
        { session: ["charge"], weekly: ["charge"] }), allocate(3, { id: "second", at: 1, estimatedUnits: 30 })]],
    ["windows-acknowledge-independently", "A report may acknowledge one window's charges alone.",
      [create(), allocate(0), spend, snapshot(2, 1, [account("a", { sessionRemaining: 45 })], { session: ["charge"] })]],
    ["reject-older-snapshot", "An older snapshot cannot restore headroom after a newer report.",
      [create(), snapshot(0, 10, [account("a", { sessionRemaining: 30 })]), snapshot(1, 5)]],
    ["reject-same-time-contradiction", "A contradictory report at the same observation time is rejected.",
      [create(), snapshot(0, 0, [account("a", { sessionRemaining: 30 })])]],
    ["same-time-key-order", "The same reading with its fields in another order is not a contradiction.",
      [create(), snapshot(0, 0, [reorderedKeys])]],
    ["reject-same-time-erases-pending", "A reused observation cannot acknowledge spend recorded after it.",
      [create(), allocate(0), spend, snapshot(2, 0, [account()], { session: ["charge"] })]],
    ["reject-stale-snapshot-writer", "A snapshot written against a stale revision cannot overwrite an allocation.",
      [create(), allocate(0), snapshot(0, 1)]],
    ["reject-drop-reserved-account", "A snapshot cannot drop a subscription that holds reservations.",
      [create(), allocate(0), snapshot(1, 1, [])]],
    ["reject-unknown-included-charge", "A snapshot cannot acknowledge an unknown charge.",
      [create(), allocate(0), snapshot(1, 1, [account()], { session: ["missing"] })]],
    ["reject-invalid-create", "Invalid quota is rejected before it is stored.", [create([account("a", { weeklyRemaining: 1001 })])]],
    ["reject-invalid-snapshot", "Invalid quota in a snapshot is rejected.", [create(), snapshot(0, 1, [account("a", { weeklyRemaining: 1001 })])]],
    ["reject-negative-observation", "An observation time is a minute on the clock.", [create([account()], { observedAt: -1 })]],
    ["reject-zero-estimate", "An allocation needs a positive estimate.", [create(), allocate(0, { estimatedUnits: 0 })]],
    ["create-with-ledger", "A state can start from an existing ledger.",
      [create([account()], { observedAt: 5, ledger: reserved(["carried", "a", 30]) }), allocate(0, { at: 5 })]],
    ["passes-spend-timing-and-planner", "The allocator passes expected spend timing and planner settings through.",
      [create([sub("early", { sessionRemaining: 4, weeklyResetAt: 10 }), sub("later")]),
        allocate(0, { id: "idle", estimatedUnits: 2, spendAt: 20, planner: "beam", beamWidth: 8 })]],
    ["retains-expiration", "The allocator keeps a subscription's expiration.",
      [create([sub("a", { expiresAt: 10 })]), allocate(0, { id: "late", estimatedUnits: 2, spendAt: 10 })]],
    ["classes-share-capacity", "Ordinary and reserve-allowed launches share one ledger across snapshots.",
      [create([protectedAccount]),
        allocate(0, { id: "ordinary", estimatedUnits: 5, useReservedCapacity: false }),
        allocate(1, { id: "waiting", estimatedUnits: 1, useReservedCapacity: false }),
        allocate(1, { id: "sensitive", estimatedUnits: 4, useReservedCapacity: true }),
        allocate(2, { id: "overflow", estimatedUnits: 1, useReservedCapacity: true }),
        allocate(2, { id: "sensitive", estimatedUnits: 4, useReservedCapacity: true }),
        snapshot(2, 1, [protectedAccount]),
        allocate(3, { id: "after-snapshot", at: 1, estimatedUnits: 1, useReservedCapacity: true })]]
  ].map(([name, why, steps]) => ({ name, why, steps }));
}

// Cost estimate cases, restating tests/cost.test.mjs.

function costCases() {
  const rising = Array.from({ length: 10 }, (_, i) => i + 1);
  const long = Array.from({ length: 60 }, (_, i) => (i < 10 ? 1000 : 1 + (i % 7)));
  const big = Number.MAX_SAFE_INTEGER;
  return [
    ["no-history-fallback", "With no history the stated default applies.", [], { defaultUnits: 12 }],
    ["defaults-no-history", "With no history and no options the default is ten units.", [], {}],
    ["cold-start-default-floor", "Below the minimum sample count the default is a floor.", [2, 3], { defaultUnits: 10 }],
    ["cold-start-expensive", "A cold start notices an expensive agent at once.", [20], {}],
    ["quantile-tail", "The nearest-rank quantile reserves for the expensive tail.", [10, 10, 10, 10, 20], {}],
    ["default-quantile", "The default is the nearest-rank 0.9 quantile.", rising, {}],
    ["mean", "The mean is an explicit alternative.", [10, 10, 10, 10, 20], { mode: "mean" }],
    ["mean-exact", "The mean of repeated integers is exact.", [10, 10, 10, 10, 10, 10], { mode: "mean" }],
    ["mean-rounds-up", "A fractional mean rounds up to whole units.", [1, 1, 1, 1, 2], { mode: "mean" }],
    ["mean-large-costs", "The mean is computed exactly for costs whose sum exceeds 2^53.", [big, big, 1, 1, 1], { mode: "mean" }],
    ["adapts-downward", "Enough cheap samples bring the estimate below the default.", [2, 2, 2, 2, 2], { defaultUnits: 10 }],
    ["recent-history-only", "Only the most recent maxSamples costs count.", [100, 100, 5, 5, 5, 5, 5], { maxSamples: 5 }],
    ["default-sample-cap", "By default only the last 50 costs count.", long, {}],
    ["quantile-zero", "Quantile zero selects the observed minimum.", [1, 2, 3, 4, 5], { quantile: 0 }],
    ["quantile-one", "Quantile one selects the observed maximum.", [1, 2, 3, 4, 5], { quantile: 1 }],
    ["minimum-samples", "A larger minimum sample count keeps a cold start longer.", [1, 1, 1, 1, 1], { minimumSamples: 6, defaultUnits: 3 }],
    ["reject-negative-cost", "Negative costs are rejected.", [-1], {}],
    ["reject-zero-cost", "Zero-cost completed agents are rejected.", [0], {}],
    ["reject-quantile-above-one", "A quantile above one is rejected.", [10], { quantile: 1.1 }],
    ["reject-negative-quantile", "A negative quantile is rejected.", [10], { quantile: -0.1 }],
    ["reject-unknown-mode", "Only the quantile and mean estimators exist.", [], { mode: "random" }],
    ["reject-negative-default", "The default must be at least one unit.", [], { defaultUnits: -1 }],
    ["reject-negative-minimum", "The minimum sample count must be at least one.", [], { minimumSamples: -1 }],
    ["reject-short-cap", "The sample cap cannot be below the minimum sample count.", [], { maxSamples: 1, minimumSamples: 5 }],
    ["reject-huge-cap", "The sample cap is at most 10000.", [], { maxSamples: 10_001 }]
  ].map(([name, why, history, options]) => ({ name, why, history, options }));
}

const files = {
  "planner.json": { kind: "planner", windows: true, cases: plannerCases },
  "planner-seeded.json": { kind: "planner", windows: true, cases: () => seededCases(40, 73) },
  "scores.json": { kind: "scores", windows: false, cases: scoreCases },
  "ledger.json": { kind: "ledger", windows: true, cases: ledgerCases },
  "allocation.json": { kind: "allocation", windows: true, cases: allocationCases },
  "cost.json": { kind: "cost", windows: false, cases: costCases }
};

export const fixtureFiles = Object.keys(files);

// Builds every fixture file as { name: object }. Inputs pass through JSON first so the
// expectations are exactly what a runner reading the file gets.
export function build() {
  return Object.fromEntries(Object.entries(files).map(([file, { kind, windows, cases }]) => {
    const seen = new Set();
    const built = cases().map((spec) => {
      if (seen.has(spec.name)) throw new Error(`${file}: duplicate case ${spec.name}`);
      seen.add(spec.name);
      return evaluate[kind](plain(spec));
    });
    return [file, { generated: GENERATED, kind, ...(windows ? { windows: WINDOWS } : {}), cases: built }];
  }));
}

const WIDTH = 120;
const isLeaf = (value) => value === null || typeof value !== "object";

function inline(value) {
  if (Array.isArray(value)) return `[${value.map(inline).join(", ")}]`;
  if (!isLeaf(value)) {
    const entries = Object.entries(value).map(([key, entry]) => `${JSON.stringify(key)}: ${inline(entry)}`);
    return entries.length ? `{ ${entries.join(", ")} }` : "{}";
  }
  return JSON.stringify(value);
}

// JSON with every value that fits on its line kept inline, and long runs of scalars packed.
function format(value, indent, used) {
  const flat = inline(value);
  if (isLeaf(value) || indent + used + flat.length <= WIDTH) return flat;
  const pad = " ".repeat(indent + 2);
  const close = " ".repeat(indent);
  const leaves = Array.isArray(value) ? value.map((entry) => isLeaf(entry) && JSON.stringify(entry))
    : Object.entries(value).map(([key, entry]) => isLeaf(entry) && `${JSON.stringify(key)}: ${JSON.stringify(entry)}`);
  if (leaves.every(Boolean)) {
    const lines = [];
    let line = "";
    for (const item of leaves) {
      if (line && pad.length + line.length + item.length + 2 > WIDTH) {
        lines.push(`${line},`);
        line = item;
      } else line = line ? `${line}, ${item}` : item;
    }
    lines.push(line);
    const [open, end] = Array.isArray(value) ? ["[", "]"] : ["{", "}"];
    return `${open}\n${lines.map((entry) => pad + entry).join("\n")}\n${close}${end}`;
  }
  if (Array.isArray(value)) return `[\n${value.map((entry) => pad + format(entry, indent + 2, 0)).join(",\n")}\n${close}]`;
  const entries = Object.entries(value).map(([key, entry]) => {
    const prefix = `${JSON.stringify(key)}: `;
    return pad + prefix + format(entry, indent + 2, prefix.length);
  });
  return `{\n${entries.join(",\n")}\n${close}}`;
}

export const render = (value) => `${format(value, 0, 0)}\n`;

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  for (const [file, content] of Object.entries(build())) {
    writeFileSync(new URL(file, import.meta.url), render(content));
    console.log(`wrote conformance/plan/${file} (${content.cases.length} cases)`);
  }
}
