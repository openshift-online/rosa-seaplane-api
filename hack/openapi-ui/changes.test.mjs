import test from "node:test";
import assert from "node:assert/strict";
import {differences, patchChanges, renderedChanges, requestedSpec} from "./changes.js";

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
test("review ignores object key order inside arrays but preserves list order", () => {
  const old = {taints:[{key:"zone", value:"east", effect:"NoSchedule"}], mirrors:["a","b"]};
  const draft = {spec:{taints:[{effect:"NoSchedule", value:"east", key:"zone"}]}};
  assert.throws(() => patchChanges(old, draft), /Change a setting/);
  draft.spec.mirrors = ["b","a"];
  assert.deepEqual(patchChanges(old, draft).map(row => row.path), ["mirrors"]);
});
test("pasted node label replacements show removals", () => {
  const old = {nodePool: {nodeLabels: {a:"x", b:"y"}}};
  const rows = patchChanges(old, {spec: {nodePool: {nodeLabels:{a:"x"}}}});
  assert.deepEqual(rows.map(r => r.path), ["nodePool.nodeLabels.b"]);
});
test("show matching fields on demand and disregard stale nested worker settings", () => {
  const submitted = {spec: {nodePool: {nodeLabels:{stale:"x"}, management:{autoRepair:false}}}};
  const rendered = {management:{autoRepair:true}};
  const projected = requestedSpec(submitted, rendered, true);
  assert.deepEqual(projected, rendered);
  assert.equal(differences(projected, rendered, {matches:true})[0].kind, "Match");
});

test("compare AWS tags by key with pool overrides and preserve the raw snapshot", () => {
  const cluster = {spec:{tags:{env:"int", team:"ops"}}};
  const resource = {spec:{tags:{team:"dev"}, nodePool:{platform:{aws:{}}}}};
  const tags = [{key:"team",value:"dev"}, {key:"env",value:"int"}, {key:"system",value:"default"}];
  const snapshot = {spec:{platform:{aws:{resourceTags:tags}}}};
  const original = structuredClone(snapshot);
  const rows = renderedChanges(resource, snapshot, true, cluster).filter(row => row.path.includes("resourceTags"));
  assert.deepEqual(rows.map(row => [row.path.split(".").pop(), row.kind]),
    [["env","Match"], ["system","Added"], ["team","Match"]]);
  assert.equal(snapshot.spec.platform.aws.resourceTags, tags);
  assert.deepEqual(snapshot, original);
});
