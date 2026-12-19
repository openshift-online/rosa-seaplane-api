import test from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {clusterGroups, format, parse, poolGroups, validateRegistries} from "./fields.js";

test("classify every writable cluster and node pool registry path for the console checklist", () => {
  const file = new URL("../api-codegen/pkg/registry/field_metadata.json", import.meta.url);
  const registry = JSON.parse(readFileSync(file, "utf8"));
  const paths = groups => Object.values(groups).flat().map(([path]) => path);
  const fields = {
    Cluster: [...paths(clusterGroups), "oidcConfigId", "dnsReservationId",
      "hostedCluster.platform.type", "hostedCluster.platform.aws.region"],
    NodePool: [...paths(poolGroups), "nodePool.platform.type", "nodePool.replicas", "nodePool.autoScaling"]
  };
  const special = new Set([
    "hostedCluster.channel", // Seaplane resolves spec.channel.
    "hostedCluster.configuration.machineConfig.allowedKernelArguments", // Gate inactive.
    "hostedCluster.platform.aws.endpointAccess", // Forced by the renderer.
    "nodePool.clusterName", // Derived from the selected parent.
    "nodePool.nodeLabels" // The renderer uses spec.labels.
  ]);
  const missing = [];
  for (const {ownerType, fieldPath, writeMode} of registry) {
    if (!Object.hasOwn(fields, ownerType) || !["mutable", "immutable"].includes(writeMode)) continue;
    const path = fieldPath.replace(/^spec\./, "");
    // The registry includes both object containers and children of compound inputs.
    const covered = fields[ownerType].some(key =>
      key === path || key.startsWith(path + ".") || path.startsWith(key + "."));
    if (!covered && !special.has(path)) missing.push(fieldPath);
  }
  assert.deepEqual(missing, [], "Review new fields and update the Features guide in features.go");
});

test("replacement maps and taints round trip, including explicit clears", () => {
  const labels = {"example.org/compute":"x", team:""};
  const taints = [{key:"dedicated", value:"gpu", effect:"NoSchedule"}];
  assert.deepEqual(parse(format(labels, "map"), "map"), labels);
  assert.deepEqual(parse(format(taints, "taints"), "taints"), taints);
  assert.deepEqual(parse("", "map"), {});
  assert.deepEqual(parse("", "taints"), []);
  assert.throws(() => parse("team=a\nteam=b", "map"));
  assert.throws(() => parse("foo=bar:Unknown", "taints"));
});

test("preserve types for node pool management settings", () => {
  assert.equal(parse("false", "bool"), false);
  assert.equal(parse("0", "budget"), 0);
  assert.equal(parse("25%", "budget"), "25%");
  assert.throws(() => parse("101%", "budget"));
  assert.equal(parse("1h30m", "duration"), "1h30m");
  assert.throws(() => parse("5", "duration"));
});

test("AWS IDs are objects and Spot prices stay decimal strings", () => {
  assert.deepEqual(parse("sg-a, sg-b", "ids"), [{id:"sg-a"}, {id:"sg-b"}]);
  assert.equal(parse("0.50", "price"), "0.50");
  assert.throws(() => parse("-0.01", "price"));
});

test("build typed network and backup objects", () => {
  assert.deepEqual(parse("10.0.0.0/16", "cidrs"), [{cidr:"10.0.0.0/16"}]);
  assert.deepEqual(parse("10.132.0.0/14 23", "pods"), [{cidr:"10.132.0.0/14", hostPrefix:23}]);
  assert.throws(() => parse("10.132.0.0/14 33", "pods"));
  assert.throws(() => parse("65536", "port"));
  const kmsKeyARN = "arn:aws:kms:us-east-1:123456789012:key/example";
  assert.deepEqual(parse(kmsKeyARN, "kms"), {platform:"AWS", aws:{kmsKeyARN}});
});

test("protect redacted trust and validate registry combinations", () => {
  assert.equal(format("REDACTED", "pem"), "");
  assert.equal(parse("CLEAR", "pem"), "");
  assert.throws(() => parse("-----BEGIN PRIVATE KEY-----", "pem"));
  assert.deepEqual(parse("corp.example insecure", "imports"), [{domainName:"corp.example", insecure:true}]);
  const policy = registrySources => ({hostedCluster:{configuration:{image:{registrySources}}}});
  assert.throws(() => validateRegistries(policy({allowedRegistries:["a"]}), policy({blockedRegistries:["b"]})));
});

test("lifecycle timestamps are UTC and cluster properties respect zero egress", () => {
  assert.equal(parse("2028-07-01T10:30","date"),"2028-07-01T10:30:00.000Z");
  assert.equal(parse("", "date"),null);
  assert.throws(() => parse("zero_egress=false", "properties"));
  assert.equal(format({team:"dev",zero_egress:"true"}, "properties"), "team=dev");
  assert.equal(parse("-10", "signed"),-10);
  assert.throws(() => parse("101", "percent"));
});

test("customer route fields and Karpenter use the HyperShift shape", () => {
  const route = parse("console console.dev.test cert", "routes");
  assert.deepEqual(route[0], {namespace:"openshift-console", name:"console", hostname:"console.dev.test", servingCertKeyPairSecret:{name:"cert"}});
  assert.equal(format(route, "routes"), "console console.dev.test cert");
  assert.equal(format(parse("role", "karpenter"), "karpenter"), "role");
});

test("editing another tag preserves equals signs in keys and significant spaces", () => {
  const tags = {"team=red":"dev", " space":"value ", cost:"10"};
  const changed = format(tags, "tags").replace('"10"', '"20"');
  assert.deepEqual(parse(changed, "tags"), {...tags, cost:"20"});
  assert.deepEqual(parse("team=dev", "tags"), {team:"dev"});
  assert.deepEqual(parse("", "tags"), {});
  assert.throws(() => parse('{"key":42}', "tags"));
});

test("clearing or shifting a route explicitly resets a previous certificate name", () => {
  const routes = parse("console console.dev.test secret\ndownloads dl.dev.test", "routes");
  for (const line of ["console console.dev.test", format(routes.slice(1), "routes")]) {
    assert.deepEqual(parse(line, "routes")[0].servingCertKeyPairSecret, {name:""});
  }
});

test("cluster timeout clears to a string and pool durations clear to null", () => {
  const field = clusterGroups["Cluster autoscaler"].find(([key]) => key.endsWith(".maxNodeProvisionTime"));
  assert.equal(parse("", field[2]), "");
  assert.equal(parse("", "duration"), null);
  assert.throws(() => parse("5", field[2]));
});
