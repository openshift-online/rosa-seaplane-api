// Run with node --test *.test.mjs (Node 22.7+).
import test from "node:test";
import assert from "node:assert/strict";
import {buildBody, checkEdit, mirrorDraft, reviewMirror, scaling, validateBody, validatePool, verifyClusterDeletion, verifyIdentity} from "./create.js";

const target = {account: "123456789012", region: "us-east-1"};
const cluster = {metadata: {name: "dev"}, spec: {hostedCluster: {release: {image: "example/image"}}}};

test("a cluster uses the channel and omits blank optional references", () => {
  const fields = {name: "dev", channel: "stable", oidc: "", dns: ""};
  const request = buildBody("clusters", fields, target);
  assert.deepEqual(request, {
    metadata: {name: "dev"},
    spec: {channel: "stable", hostedCluster: {networking: {}, platform: {type: "AWS"}}}
  });
  assert.equal(validateBody("clusters", JSON.stringify(request)), "dev");

  const {spec} = buildBody("clusters", {...fields, aws: true, prefix: "dev", vpc: "vpc-1",
    subnet: "subnet-1", zone: "us-east-1a", oidc: "oidc-uid", dns: "dns-uid"}, target);
  assert.equal(spec.oidcConfigId, "oidc-uid");
  assert.equal(spec.dnsReservationId, "dns-uid");
  const {aws} = spec.hostedCluster.platform;
  assert.equal(aws.region, target.region);
  assert.equal(aws.rolesRef.storageARN, "arn:aws:iam::123456789012:role/dev-ebs-csi");
  assert.deepEqual(aws.cloudProviderConfig, {vpc: "vpc-1", zone: "us-east-1a", subnet: {id: "subnet-1"}});
});

test("node pools bind to the selected cluster and preserve zero replicas", () => {
  const fields = {name: "workers", replicas: "0"};
  const request = buildBody("nodepools", fields, target, cluster);
  assert.deepEqual(request, {metadata: {name: "dev.workers"}, spec: {nodePool: {replicas: 0}}});
  assert.equal(validateBody("nodepools", JSON.stringify(request), cluster), "dev.workers");
  const {spec} = buildBody("nodepools", {...fields, aws: true, instanceType: "m5.large",
    instanceProfile: "worker", subnet: "subnet-1"}, target, cluster);
  assert.deepEqual(spec.nodePool.release, {image: "example/image"});
  assert.equal(spec.nodePool.platform.aws.subnet.id, "subnet-1");
  for (const name of ["elsewhere.workers", "dev.", "dev.extra.part"]) {
    request.metadata.name = name;
    assert.throws(() => validateBody("nodepools", JSON.stringify(request), cluster));
  }
});

test("managed OIDC omits values from the unmanaged form", () => {
  const details = {issuerUrl: "https://example.invalid", secretArn: "secret", installerRoleArn: "installer"};
  const create = mode => buildBody("oidc_configs", {name: "dev", mode, ...details}).spec;
  assert.deepEqual(create("managed"), {type: "managed"});
  assert.deepEqual(create("unmanaged"), {type: "unmanaged", ...details});
});

test("reject malformed JSON, invalid names and pasted server state before review", () => {
  const validate = body => validateBody("clusters", body);
  for (const body of ["{", "null", "[]", "{}", '{"metadata":{"name":"dev"},"spec":{}}']) {
    assert.throws(() => validate(body));
  }
  const spec = {channel: "stable"};
  for (const metadata of [{name: "dev", uid: "old"}, {name: "bad.name"}, {name: "a".repeat(19)}]) {
    assert.throws(() => validate(JSON.stringify({metadata, spec})));
  }
});

test("scale to zero and explicitly clear the previous mode only when switching", () => {
  const auto = {scaling: "auto", min: "0", max: "3"};
  const old = {replicas: 2};
  const enabled = scaling(auto, old);
  assert.deepEqual(enabled, {replicas: null, autoScaling: {min: 0, max: 3}});
  assert.deepEqual(scaling(auto, enabled), {});
  assert.deepEqual(scaling({replicas:"0"}, enabled), {replicas:0, autoScaling:null});
  assert.throws(() => validatePool({nodePool:{replicas:1}}, {nodePool:enabled}));
  assert.throws(() => validatePool({nodePool:{autoScaling:{min:2,max:1}}}));
  assert.throws(() => validatePool({nodePool:{replicas:0}}, {maxUnavailable:1}));
});

test("guard worker disk size and conflicting placement requests", () => {
  const check = aws => validatePool({nodePool: {platform: {aws}}});
  assert.throws(() => check({rootVolume: {size: 4}}));
  assert.throws(() => check({placement: {marketType: "Spot", tenancy: "host"}}));
  assert.throws(() => check({placement: {marketType: "CapacityBlocks"}}));
  check({placement: {marketType: "Spot", spot: {maxPrice: "0.30"}}});
});

test("image mirrors create, then PATCH only the replaceable destinations", () => {
  const fields = {name:"corp", source:"corp.test/base", mirrors:"mirror.test/base"};
  const created = mirrorDraft(fields);
  assert.equal(reviewMirror(JSON.stringify(created)).name, "corp");
  const edit = mirrorDraft({...fields, mirrors:"a.test/repo\nb.test/repo"}, created);
  assert.deepEqual(edit, {mirrors:["a.test/repo","b.test/repo"]});
  assert.equal(reviewMirror(JSON.stringify(edit), created).changes[0].path, "mirrors");
  assert.throws(() => reviewMirror(JSON.stringify(created), created));
  assert.throws(() => reviewMirror('{"mirrors":[]}', created));
});

test("reject immutable fields and redacted trust placeholders in pasted edits", () => {
  for (const spec of [{dnsReservationId:null}, {hostedCluster:{networking:{}}}, {properties:{zero_egress:"true"}},
    {additionalTrustBundle:"REDACTED"}, {nodePool:{platform:{aws:{imageType:"Windows"}}}}]) {
    assert.throws(() => checkEdit(spec));
  }
  checkEdit({nodePool:{replicas:0}});
});
test("validate autoscaling patches against unchanged bounds", () => {
  const current = {nodePool: {autoScaling:{min:1, max:5}}};
  validatePool({nodePool:{autoScaling:{max:7}}}, current);
  assert.throws(() => validatePool({nodePool:{autoScaling:{min:6}}}, current));
});

test("parent preflight rejects a missing, reused or deleting cluster before a child write", async () => {
  const parent = {metadata:{name:"dev", uid:"old"}};
  const get = async path => {
    assert.equal(path, "clusters/dev");
    return parent;
  };
  assert.equal(await verifyIdentity(get, "clusters/dev", parent), parent);
  for (const metadata of [{}, {uid:"new"}, {uid:"old", deletionTimestamp:"now"}]) {
    await assert.rejects(verifyIdentity(async () => ({metadata}), "clusters/dev", parent));
  }
  await assert.rejects(verifyIdentity(get, "clusters/dev", {metadata:{}}));
});

test("DNS creation supplies only a name and empty reservation spec", () => {
  const draft = buildBody("dns_reservations", {name:"dev.dns", channel:"unrelated"});
  assert.deepEqual(draft, {metadata:{name:"dev.dns"}, spec:{}});
  assert.equal(validateBody("dns_reservations", JSON.stringify(draft)), "dev.dns");
  draft.metadata.name = "bad/path";
  assert.throws(() => validateBody("dns_reservations", JSON.stringify(draft)));
});

test("cluster deletion rechecks the reviewed identity, phase and protection before sending", async () => {
  const metadata = {name:"dev", uid:"old"};
  const original = {metadata, status:{phase:"Provisioning"}};
  const path = "clusters/dev";
  for (const change of [
    {metadata:{...metadata, uid:"new"}}, {metadata:{...metadata, name:"other"}},
    {metadata:{...metadata, deletionTimestamp:"now"}}, {status:{phase:"Deleting"}},
    {status:{phase:"Ready"}}, {spec:{deleteProtection:true}}
  ]) {
    const calls = [];
    const api = async (...args) => { calls.push(args); return {...original, ...change}; };
    await assert.rejects(verifyClusterDeletion(api, path, original));
    assert.deepEqual(calls, [[path]]);
  }
  await verifyClusterDeletion(async () => original, path, original);
});
