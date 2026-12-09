import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import { test } from "node:test";
import { build, evaluate, fixtureFiles, render } from "../conformance/plan/generate.mjs";

// The demand/plan fixtures are generated from this reference. These tests fail when a checked-in
// file no longer matches the generator, and replay every case from the parsed file alone, the way
// another implementation's runner reads it. See ../conformance/plan/README.md.

const dir = new URL("../conformance/plan/", import.meta.url);
const generated = build();

test("conformance/plan holds exactly the generated fixture files", () => {
  const onDisk = readdirSync(dir).filter((name) => name.endsWith(".json")).sort();
  assert.deepEqual(onDisk, [...fixtureFiles].sort());
});

for (const file of fixtureFiles) {
  const text = readFileSync(new URL(file, dir), "utf8");

  test(`${file} is current`, () => {
    assert.ok(text === render(generated[file]), `conformance/plan/${file} is stale; run node conformance/plan/generate.mjs`);
  });

  const fixture = JSON.parse(text);
  for (const testCase of fixture.cases) {
    test(`${file}: ${testCase.name}`, () => assert.deepEqual(evaluate[fixture.kind](testCase), testCase));
  }
}
