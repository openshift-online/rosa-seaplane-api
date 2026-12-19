import test from "node:test";
import assert from "node:assert/strict";
import {differences, requestedSpec} from "./changes.js";

test("distinguish defaults, missing fields, overrides and arrays", () => {
  const a = {network: {cidr: ["a"]}, preserved: false, count: 0};
  const b = {network: {cidr: ["b"]}, preserved: false, fips: false};
  assert.deepEqual(differences(a, b).map(r => [r.path, r.kind]),
    [["count", "Missing"], ["fips", "Added"], ["network.cidr", "Changed"]]);
});

test("project root pool controls without mutating the API snapshot", () => {
  const resource = {spec: {labels: {team: "dev"}, autoRepair: false, maxUnavailable: 0, nodePool: {replicas: 2}}};
  assert.deepEqual(requestedSpec(resource, {management: {upgradeType: "InPlace"}}, true), {
    nodeLabels: {team: "dev"}, replicas: 2, management: {autoRepair: false, inPlace: {maxUnavailable: 0}}
  });
  assert.deepEqual(resource.spec.nodePool, {replicas: 2});
});

import {patchChanges} from "./changes.js";
test("review only changes, including entries removed from replacement maps", () => {
  const old = {tags: {a:"x", b:"y"}, labels: {n:"v"}, properties: {keep:"a"}, nodePool: {replicas:2}};
  const next = {spec: {tags: {a:"x"}, labels: {}, properties: {add:"b"}, nodePool: {replicas:0}}};
  const rows = patchChanges(old, next);
  assert.deepEqual(rows.map(r => r.path), ["nodePool.replicas", "properties.add", "tags.b", "labels.n"]);
  assert.throws(() => patchChanges(old, {spec: {nodePool: {replicas:2}}}));
  assert.throws(() => patchChanges(old, {spec: {}, status: {}}));
});
test("unchanged empty objects and arrays do not signal concurrent edits", () => {
  const spec = {hostedCluster: {networking: {}, platform: {roles: ["a"]}}};
  assert.deepEqual(differences(spec, structuredClone(spec)), []);
});
test("pasted node label replacements show removals", () => {
  const old = {nodePool: {nodeLabels: {a:"x", b:"y"}}};
  const rows = patchChanges(old, {spec: {nodePool: {nodeLabels:{a:"x"}}}});
  assert.deepEqual(rows.map(r => r.path), ["nodePool.nodeLabels.b"]);
});
