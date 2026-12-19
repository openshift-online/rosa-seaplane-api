import test from "node:test";
import assert from "node:assert/strict";
import {format, parse} from "./fields.js";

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

import {validateRegistries} from "./fields.js";
test("protect redacted trust and validate registry combinations", () => {
  assert.equal(format("REDACTED", "pem"), "");
  assert.equal(parse("CLEAR", "pem"), "");
  assert.throws(() => parse("-----BEGIN PRIVATE KEY-----", "pem"));
  assert.deepEqual(parse("corp.example insecure", "imports"), [{domainName:"corp.example", insecure:true}]);
  const policy = registrySources => ({hostedCluster:{configuration:{image:{registrySources}}}});
  assert.throws(() => validateRegistries(policy({allowedRegistries:["a"]}), policy({blockedRegistries:["b"]})));
});
