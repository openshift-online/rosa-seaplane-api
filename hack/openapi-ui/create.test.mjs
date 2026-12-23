// Run with node --test *.test.mjs (Node 22.7+).
import test from "node:test";
import assert from "node:assert/strict";
import {availableIssuer, buildBody, checkBinding, matchesInfrastructure, checkEdit, mirrorDraft, reviewMirror, scaling, validateBody, validatePool, verifyClusterDeletion, verifyIdentity} from "./create.js";

const target = {account: "123456789012", region: "us-east-1"};
const cluster = {metadata: {name: "dev"}, spec: {hostedCluster: {release: {image: "example/image"}}}};

const clusterFields = {name: "dev", channel: "candidate-5.1", oidc: "oidc-uid", prefix: "dev",
  vpc: "vpc-1", subnet: "subnet-1", zone: "us-east-1a"};
const reviewCluster = body => validateBody("clusters", JSON.stringify(body));

test("cluster creation always includes existing AWS resources and the chosen OIDC UID", () => {
  const request = buildBody("clusters", clusterFields, target);
  const {spec} = request;
  assert.equal(reviewCluster(request), "dev");
  assert.equal(spec.channel, clusterFields.channel);
  assert.equal(spec.oidcConfigId, "oidc-uid");
  assert.equal(spec.dnsReservationId, undefined);
  assert.equal(buildBody("clusters", {...clusterFields, dns:"dns-uid"}, target).spec.dnsReservationId, "dns-uid");
  const {aws} = spec.hostedCluster.platform;
  assert.equal(aws.region, target.region);
  assert.equal(aws.rolesRef.storageARN, "arn:aws:iam::123456789012:role/dev-ebs-csi");
  assert.deepEqual(aws.cloudProviderConfig, {vpc: "vpc-1", zone: "us-east-1a", subnet: {id: "subnet-1"}});
});

test("a suggested role prefix keeps its IAM path in every generated ARN", () => {
  const request = buildBody("clusters", {...clusterFields, prefix: "teams/rosa/dev"}, target);
  assert.equal(reviewCluster(request), "dev");
  const roles = Object.values(request.spec.hostedCluster.platform.aws.rolesRef);
  assert.equal(roles.length, 7);
  for (const arn of roles) assert.ok(arn.startsWith("arn:aws:iam::123456789012:role/teams/rosa/dev-"));
});

test("DNS reservation is optional through 18 characters and required for longer cluster names", () => {
  const draft = buildBody("clusters", {...clusterFields, name:"a".repeat(18)}, target);
  assert.equal(reviewCluster(draft), draft.metadata.name);
  draft.metadata.name += "b";
  for (const id of [undefined, "  ", 42]) {
    draft.spec.dnsReservationId = id;
    assert.throws(() => reviewCluster(draft), /DNS reservation/);
  }
  draft.spec.dnsReservationId = "dns-uid";
  assert.equal(reviewCluster(draft), draft.metadata.name);
});

test("reject a type-only platform and incomplete AWS or OIDC fields before review", () => {
  const missingAWS = {metadata:{name:"demo"}, spec:{channel:"candidate-5.1", hostedCluster:{networking:{}, platform:{type:"AWS"}}}};
  assert.throws(() => reviewCluster(missingAWS), /platform.aws/);
  for (const field of ["prefix", "vpc", "subnet", "zone", "oidc"]) {
    assert.throws(() => reviewCluster(buildBody("clusters", {...clusterFields, [field]:"  "}, target)), field);
  }
  const draft = buildBody("clusters", clusterFields, target);
  const missingIssuer = structuredClone(draft);
  delete missingIssuer.spec.oidcConfigId;
  assert.throws(() => reviewCluster(missingIssuer), /oidcConfigId/);
  for (const platform of [null, {type:"AWS", aws:{}}, {type:"Other", aws:draft.spec.hostedCluster.platform.aws}]) {
    const body = structuredClone(draft);
    body.spec.hostedCluster.platform = platform;
    assert.throws(() => reviewCluster(body), /platform/);
  }
  for (const region of ["", " ", null, 42]) {
    draft.spec.hostedCluster.platform.aws.region = region;
    assert.throws(() => reviewCluster(draft), /region/);
  }
});

test("require every role in edited JSON and accept an individual ARN override", () => {
  const draft = buildBody("clusters", clusterFields, target);
  const aws = draft.spec.hostedCluster.platform.aws;
  aws.rolesRef.storageARN = "arn:aws:iam::123456789012:role/ops/custom-storage";
  assert.equal(reviewCluster(draft), "dev");
  const override = storageARN => ({hostedCluster:{platform:{aws:{rolesRef:{storageARN}}}}});
  checkEdit(override(aws.rolesRef.storageARN));
  const misCased = structuredClone(draft);
  misCased.spec.hostedCluster.platform.aws.rolesRef.storageArn = "invalid";
  assert.throws(() => reviewCluster(misCased), /storageArn/);
  assert.throws(() => checkEdit({hostedCluster:{platform:{aws:{rolesRef:{storageArn:"invalid"}}}}}), /storageArn/);
  for (const name of ["dev*", "ops/", "a".repeat(65), "ops/role:bad"]) {
    const arn = "arn:aws:iam::123456789012:role/" + name;
    assert.throws(() => checkEdit(override(arn)), /storageARN/);
    const invalid = structuredClone(draft);
    invalid.spec.hostedCluster.platform.aws.rolesRef.storageARN = arn;
    assert.throws(() => reviewCluster(invalid), /storageARN/);
  }
  for (const key of ["ingressARN", "imageRegistryARN", "storageARN", "networkARN",
    "kubeCloudControllerARN", "nodePoolManagementARN", "controlPlaneOperatorARN"]) {
    const original = aws.rolesRef[key];
    for (const value of [undefined, "  ", 42, "arn:aws:iam::123456789012:user/dev"]) {
      aws.rolesRef[key] = value;
      assert.throws(() => reviewCluster(draft), new RegExp(key));
    }
    aws.rolesRef[key] = original;
  }
  delete aws.rolesRef;
  assert.throws(() => reviewCluster(draft), /rolesRef/);
});

test("offer pending managed issuers and ready unmanaged issuers only when available", () => {
  const config = (type, phase, metadata) => ({metadata:{uid:"uid", ...metadata}, spec:{type}, status:{phase}});
  assert.ok(availableIssuer(config("managed", "Pending")));
  assert.ok(availableIssuer(config("managed", "Ready")));
  assert.ok(availableIssuer(config("unmanaged", "Ready")));
  assert.equal(availableIssuer(config("unmanaged", "Pending")), false);
  assert.equal(availableIssuer(config("managed", "Error")), false);
  for (const metadata of [{uid:""}, {deletionTimestamp:"now"}, {labels:{"seaplane.io/claimed-by-cluster-uid":"used"}}]) {
    assert.equal(availableIssuer(config("managed", "Ready", metadata)), false);
  }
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

test("the operator renders two replicas when scaling is omitted", () => {
  assert.deepEqual(scaling({replicas:"2"}, {}), {});
  assert.deepEqual(scaling({replicas:"0"}, {}), {replicas:0});
  assert.deepEqual(scaling({replicas:"2"}), {replicas:2});
});

test("validate upgrade budgets against saved settings and defaults", () => {
  for (const maxSurge of [0, "0%"]) {
    for (const maxUnavailable of [null, 0, "0%"]) {
      assert.throws(() => validatePool({maxSurge}, {maxUnavailable}), /cannot both be 0/);
      assert.throws(() => validatePool({maxUnavailable}, {maxSurge}), /cannot both be 0/);
    }
    assert.throws(() => validatePool({maxSurge}), /cannot both be 0/);
    validatePool({maxSurge}, {maxUnavailable:1});
    validatePool({maxSurge:null}, {maxSurge});
  }
  validatePool({maxUnavailable:0});
});

test("placement edits merge reservation fields and require explicit resets", () => {
  const pool = placement => ({nodePool:{platform:{aws:{placement}}}});
  const blocks = pool({marketType:"CapacityBlocks", capacityReservation:{id:"cr-0123456789abcdef0"}});
  validatePool(pool({capacityReservation:{preference:"CapacityReservationsOnly"}}), blocks);
  assert.throws(() => validatePool(pool({capacityReservation:{preference:"Open"}}), blocks), /incompatible/);
  validatePool(pool({marketType:"OnDemand", capacityReservation:{id:null, preference:"Open"}}), blocks);
  assert.throws(() => validatePool(pool({capacityReservation:null}), blocks), /reservation ID/);
  assert.throws(() => validatePool(pool({marketType:"Spot"}), blocks), /no capacity reservation/);
  validatePool(pool({marketType:"Spot", capacityReservation:null}), blocks);
  const spot = pool({marketType:"Spot", spot:{maxPrice:"0.20"}});
  assert.throws(() => validatePool(pool({marketType:"OnDemand"}), spot), /Spot options/);
  assert.throws(() => validatePool(pool({marketType:"OnDemand", spot:null}), spot), /Spot options/);
  assert.throws(() => validatePool(pool({marketType:"Spot", spot:{maxPrice:""}})), /Spot price/);
  validatePool(pool({marketType:"OnDemand", spot:{maxPrice:""}}), spot);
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
  checkEdit({nodePool:{replicas:0}}, "nodepools");
});

test("reject misspelled patch fields before review and allow free-form tag keys", () => {
  assert.throws(() => checkEdit({deleteProtecion:true}, "clusters"), /spec.deleteProtecion/);
  assert.throws(() => checkEdit({deleteProtection:true}, "nodepools"), /spec.deleteProtection/);
  checkEdit({deleteProtection:true, tags:{deleteProtecion:"customer"}}, "clusters");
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

test("the network stack's private zone must match the effective hosted cluster name", () => {
  const stack = {stack:"demo-vpc",name:"demo"};
  const dns = new Map([["uid","demo"],["other","unrelated"]]);
  checkBinding(stack,"demo","",dns);
  checkBinding(stack,"a-longer-display-name","uid",dns);
  assert.throws(() => checkBinding(stack,"wrong","",dns),/internal name/);
  assert.throws(() => checkBinding(stack,"demo","other",dns),/internal name/);
  assert.throws(() => checkBinding(stack,"demo","missing",dns),/listed DNS/);
  checkBinding({},"unbound","",dns);
});

test("infrastructure verification applies only to the actual generated roles, issuer and network", () => {
  const config={values:{name:"dev",prefix:"dev"},done:[{},{},{uid:"oidc-uid"},{},
    {vpc:"vpc-1",subnet:"subnet-1",zone:"us-east-1a"}]};
  const {spec} = buildBody("clusters", clusterFields, target);
  assert.ok(matchesInfrastructure(config,spec,target));
  assert.ok(!matchesInfrastructure(config,{...spec,oidcConfigId:"other"},target));
  const {aws}=spec.hostedCluster.platform;
  for (const [object,key] of [[aws,"region"],[aws.cloudProviderConfig,"vpc"],[aws.cloudProviderConfig,"zone"],
    [aws.cloudProviderConfig.subnet,"id"],...Object.keys(aws.rolesRef).map(key=>[aws.rolesRef,key])]) {
    const saved=object[key];
    object[key]="changed";
    assert.ok(!matchesInfrastructure(config,spec,target),key);
    object[key]=saved;
  }
});
