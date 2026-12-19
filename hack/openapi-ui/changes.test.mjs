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
