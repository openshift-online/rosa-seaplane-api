import test from "node:test";
import assert from "node:assert/strict";
import {getPolicy, getResource, loadClusterView} from "./resources.js";

const cluster = {metadata:{name:"dev", uid:"parent"}};
const pool = {metadata:{name:"dev.workers", labels:{"seaplane.io/cluster-uid":"parent"}}};

function requests(t, ...responses) {
  const previous = globalThis.document;
  globalThis.document = {querySelector:() => ({dataset:{token:"test"}})};
  t.after(() => { globalThis.document = previous; });
  const calls = [];
  t.mock.method(globalThis, "fetch", async (url, options) => {
    calls.push(options.method + " " + url);
    const body = responses.shift();
    assert.ok(body, "unexpected request " + url);
    return body instanceof Response ? body : Response.json(body);
  });
  return calls;
}

test("only tables page through clusters and cluster-scoped node pools", async t => {
  const calls = requests(t, {items:[cluster], total:1}, cluster,
    {items:[pool], total:2}, {items:[{metadata:{name:"dev.extra"}}], total:2});
  assert.deepEqual((await loadClusterView()).clusters, [cluster]);
  const {pools} = await loadClusterView("dev", "pools");
  assert.deepEqual(pools.map(p => p.metadata.name), ["dev.extra", "dev.workers"]);
  assert.deepEqual(calls, [
    "GET /api/v0/clusters?limit=100&offset=0",
    "GET /api/v0/clusters/dev",
    "GET /api/v0/nodepools?clusterId=parent&limit=100&offset=0",
    "GET /api/v0/nodepools?clusterId=parent&limit=100&offset=1"
  ]);
});

test("cluster and node pool details and refreshes use named resources", async t => {
  const updated = {...pool, status:{replicas:3}};
  const calls = requests(t, cluster, cluster, pool, cluster, updated);
  assert.deepEqual((await loadClusterView("dev", "configuration")).cluster, cluster);
  assert.deepEqual((await loadClusterView("dev", "pools", "dev.workers")).pool, pool);
  assert.deepEqual((await loadClusterView("dev", "pools", "dev.workers")).pool, updated);
  assert.deepEqual(calls, [
    "GET /api/v0/clusters/dev",
    "GET /api/v0/clusters/dev", "GET /api/v0/nodepools/dev.workers",
    "GET /api/v0/clusters/dev", "GET /api/v0/nodepools/dev.workers"
  ]);
});

test("a pool must belong to this cluster name and current UID", async t => {
  const replacement = {metadata:{name:"dev", uid:"new"}};
  const calls = requests(t, cluster, replacement, pool);
  await assert.rejects(loadClusterView("dev", "pools", "other.workers"), /not found in this cluster/);
  await assert.rejects(loadClusterView("dev", "pools", "dev.workers"), /not found in this cluster/);
  assert.ok(!calls.some(path => path.includes("other.workers")));
});

test("account detail links and policy revision checks fetch one named resource", async t => {
  const policy = {type:"managed", id:"NetworkAdmin"};
  const item = {metadata:{name:"test"}};
  const calls = requests(t, item, item, policy);
  await getResource("oidc_configs", "test");
  await getResource("dns_reservations", "test");
  assert.deepEqual(await getPolicy(policy), policy);
  assert.deepEqual(calls, [
    "GET /api/v0/oidc_configs/test", "GET /api/v0/dns_reservations/test",
    "GET /api/v0/authz/policies/NetworkAdmin?type=managed"
  ]);
});

test("denied or missing details never fall back to listing", async t => {
  const denied = () => new Response("denied", {status:403});
  const calls = requests(t, denied(), cluster, new Response("gone", {status:404}), denied());
  await assert.rejects(loadClusterView("dev"), {status:403});
  await assert.rejects(loadClusterView("dev", "pools", "dev.workers"), {status:404});
  await assert.rejects(getPolicy({type:"custom",id:"reader"}), {status:403});
  assert.deepEqual(calls, [
    "GET /api/v0/clusters/dev", "GET /api/v0/clusters/dev",
    "GET /api/v0/nodepools/dev.workers", "GET /api/v0/authz/policies/reader?type=custom"
  ]);
});

test("unsafe detail links are rejected before making a request", async t => {
  const calls = requests(t);
  await assert.rejects(loadClusterView(".."), /valid resource/);
  await assert.rejects(getResource("oidc_configs", "a?extra"), /valid resource/);
  await assert.rejects(getResource("authz/policies", "reader"), /resource type/);
  assert.deepEqual(calls, []);
});
