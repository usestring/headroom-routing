import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { calculateHeadroom, rankAccounts } from "../src/index.mjs";

// The conformance fixtures are the canonical statement of the policy both
// implementations must follow. See ../conformance/README.md.

const read = (name) => JSON.parse(readFileSync(new URL(`../conformance/${name}`, import.meta.url)));
const cases = read("cases.json");
const known = read("known-divergences.json").filter((entry) => entry.impl === "js");

// Window names carry their period in the fixture; the JS input takes it as
// metadata rather than deriving it from the name the way the Go API does.
const labels = { five_hour: ["5h", 5], seven_day: ["weekly", 168] };

const reasons = {
  ok: "ok",
  unknown: "unread",
  unavailable: "unread",
  partial: "unread",
  stale: "stale",
  "reset-unobserved": "stale",
  reserve: "reserve",
  exhausted: "limit"
};

const canonicalReason = (status) => reasons[status] ?? "error";

function accountOf(entry, nowMs) {
  const observedAt = entry.observedAt ?? new Date(nowMs).toISOString();
  const windows = Object.entries(entry.windows).map(([name, window]) => {
    const [label, durationHours] = labels[name] ?? [];
    return {
      name,
      label,
      durationHours,
      usedPercent: window.usedPercent,
      observedAt,
      resetsAt: window.resetsAt ?? null
    };
  });
  return { id: entry.id, provider: "claude", scope: "conformance", status: "ok", windows };
}

function failuresOf(testCase) {
  const nowMs = Date.parse(testCase.now);
  const report = calculateHeadroom(testCase.accounts.map((account) => accountOf(account, nowMs)), { nowMs });
  const byId = new Map(report.accounts.map((account) => [account.id, account]));
  const failures = [];
  for (const [id, want] of Object.entries(testCase.want.accounts ?? {})) {
    const got = byId.get(id);
    if (want.usable !== undefined && got.usable !== want.usable) {
      failures.push({ field: `${id}.usable`, got: String(got.usable), want: String(want.usable) });
    }
    if (want.reason !== undefined && canonicalReason(got.status) !== want.reason) {
      failures.push({ field: `${id}.reason`, got: canonicalReason(got.status), want: want.reason });
    }
  }
  if (testCase.want.rank !== undefined) {
    const got = rankAccounts(report.accounts).map((account) => account.id);
    if (JSON.stringify(got) !== JSON.stringify(testCase.want.rank)) {
      failures.push({ field: "rank", got: JSON.stringify(got), want: JSON.stringify(testCase.want.rank) });
    }
  }
  return failures;
}

for (const testCase of cases) {
  test(`conformance: ${testCase.name}`, (t) => {
    const expected = new Map(known.filter((entry) => entry.case === testCase.name).map((entry) => [entry.field, entry.why]));
    const seen = new Set();
    for (const failure of failuresOf(testCase)) {
      if (expected.has(failure.field)) {
        seen.add(failure.field);
        t.diagnostic(`known divergence ${failure.field}: got ${failure.got}, fixture says ${failure.want} (${expected.get(failure.field)})`);
        continue;
      }
      assert.equal(failure.got, failure.want, failure.field);
    }
    for (const field of expected.keys()) {
      assert.ok(seen.has(field), `${field} no longer diverges: remove the known-divergence entry`);
    }
  });
}
