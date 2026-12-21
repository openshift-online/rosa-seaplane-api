import test from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {clusterGroups, format, parse, poolGroups, validateRegistries} from "./fields.js";

test("classify every writable cluster and node pool registry path for the console checklist", () => {
  const file = new URL("../api-codegen/pkg/registry/field_metadata.json", import.meta.url);
  const registry = JSON.parse(readFileSync(file, "utf8"));
  const paths = groups => Object.values(groups).flat().filter(([, , type]) => !["reset","resetSpot"].includes(type)).map(([path]) => path);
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
  // A single writable object may require several independent controls.
  const children = {
    "hostedCluster.autoscaling": ["scaling", "maxNodesTotal", "maxNodeProvisionTime", "maxPodGracePeriod",
      "podPriorityThreshold", "balancingIgnoredLabels", "expanders", "maxFreeDifferenceRatioPercent",
      "kubeClientBurst", "kubeClientQPS", "scaleDown.delayAfterAddSeconds", "scaleDown.delayAfterDeleteSeconds",
      "scaleDown.delayAfterFailureSeconds", "scaleDown.unneededDurationSeconds", "scaleDown.utilizationThresholdPercent"],
    "hostedCluster.configuration.image": ["allowedRegistriesForImport", "registrySources.allowedRegistries",
      "registrySources.blockedRegistries", "registrySources.insecureRegistries"],
    "hostedCluster.configuration.ingress": ["componentRoutes"],
    "hostedCluster.configuration.proxy": ["httpProxy", "httpsProxy", "noProxy"],
    "hostedCluster.configuration.scheduler": ["profile"],
    "hostedCluster.networking.apiServer": ["allowedCIDRBlocks", "advertiseAddress", "port"],
    "hostedCluster.platform.aws.cloudProviderConfig": ["vpc", "zone", "subnet.id"],
    "hostedCluster.release": ["image"],
    "nodePool.platform.aws.placement": ["marketType", "spot.maxPrice", "tenancy",
      "capacityReservation.id", "capacityReservation.preference"],
    "nodePool.platform.aws.subnet": ["id"],
    "nodePool.release": ["image"]
  };
  // These parsers produce several registry fields from one control.
  const compound = {
    "hostedCluster.configuration.image.allowedRegistriesForImport": ["domainName", "insecure"],
    "hostedCluster.configuration.ingress.componentRoutes": ["hostname", "name", "namespace", "servingCertKeyPairSecret"],
    "hostedCluster.etcd.managed.backup": ["aws.kmsKeyARN", "platform"]
  };
  for (const [key, parts] of Object.entries(compound)) {
    if (fields.Cluster.includes(key)) fields.Cluster.push(...parts.map(part => key + "." + part));
  }
  const missing = [];
  for (const {ownerType, fieldPath, writeMode} of registry) {
    if (!Object.hasOwn(fields, ownerType) || !["mutable", "immutable"].includes(writeMode)) continue;
    const path = fieldPath.replace(/^spec\./, "");
    if (special.has(path)) continue;
    for (const key of children[path]?.map(child => path + "." + child) ?? [path]) {
      if (!fields[ownerType].includes(key)) missing.push(key);
    }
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
  const surge = poolGroups["Repair and upgrades"].find(([key]) => key === "maxSurge")[2];
  assert.equal(parse("125%", surge), "125%");
  assert.equal(parse("2", surge), 2);
  assert.throws(() => parse("01%", surge));
  assert.throws(() => parse("125%", "budget"));
  assert.equal(parse("1h30m", "duration"), "1h30m");
  assert.throws(() => parse("5", "duration"));
});

test("AWS IDs are objects and Spot prices stay decimal strings", () => {
  assert.deepEqual(parse("sg-a, sg-b", "ids"), [{id:"sg-a"}, {id:"sg-b"}]);
  assert.equal(parse("0.50", "price"), "0.50");
  assert.throws(() => parse("-0.01", "price"));
  assert.throws(() => parse("", "price"));
  assert.equal(parse("Remove", "reset"), null);
  assert.deepEqual(parse("Remove", "resetSpot"), {maxPrice:""});
  assert.throws(() => parse("1".repeat(21), "price"));
  assert.equal(parse("", "reservation"), null);
  assert.throws(() => parse("cr-123", "reservation"));
  assert.equal(parse("cr-0123456789abcdef0", "reservation"), "cr-0123456789abcdef0");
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
  const allowedRegistries = ["image-registry.openshift-image-registry.svc:5000", "quay.io", "registry.redhat.io", "registry.access.redhat.com"];
  validateRegistries(policy({allowedRegistries}));
  assert.throws(() => validateRegistries(policy({allowedRegistries}), policy({blockedRegistries:["b"]})), /either allowed or blocked/);
  assert.throws(() => validateRegistries(policy({allowedRegistries:["a"]})), /required platform registries/);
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
  const timeouts = poolGroups["Repair and upgrades"].filter(([key]) => key.endsWith("Timeout"));
  assert.equal(timeouts.length, 2);
  for (const [, , type] of timeouts) assert.equal(parse("", type), null);
  for (const [, , type] of [field, ...timeouts]) {
    assert.equal(parse("1m1.5s", type), "1m1.5s");
    assert.equal(parse("250.5ms", type), "250.5ms");
    assert.throws(() => parse("1.2.3s", type));
  }
  assert.throws(() => parse("5", field[2]));
});
