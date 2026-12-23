import test from "node:test";
import assert from "node:assert/strict";
import {deletable, deleteClusterRequest, registerRole, segment} from "./resources.js";

test("only identifiable unclaimed resources can be deleted", () => {
  const metadata = {name:"dev", uid:"current"};
  assert.ok(deletable({metadata}));
  for (const change of [{deletionTimestamp:"now"}, {uid:""}, {labels:{"seaplane.io/claimed-by-cluster-uid":"owner"}}]) {
    assert.ok(!deletable({metadata:{...metadata, ...change}}));
  }
  for (const invalid of ["..", "a/b", "foo?x", "a#b", ""]) assert.throws(() => segment(invalid));
  assert.equal(segment("dev.worker"), "dev.worker");
});

test("installer association only sends the selection and revision", () => {
  const spec = {prefix:"demo", path:"/", configurationRevision:"a".repeat(64)};
  assert.deepEqual(registerRole({...spec, accountId:"untrusted"}).body, {metadata:{name:"installer"}, spec});
  assert.throws(() => registerRole({...spec, configurationRevision:"bad"}));
  for (const path of ["/", "/rosa/", "/" + "a".repeat(510) + "/"]) registerRole({...spec, path});
  for (const path of ["no-slash", "//", "/café/", "/?/", "/*/", "/a b/", "/\u007f/", "/" + "a".repeat(511) + "/"]) {
    assert.throws(() => registerRole({...spec, path}), /IAM path/);
  }
});

test("cluster deletion uses the confirmed name, with no request body or readiness requirement", () => {
  const metadata = {name:"dev", uid:"cluster-uid"};
  for (const phase of ["Provisioning", "Failed", "Ready", undefined]) {
    const cluster = {metadata, status:{phase}};
    assert.deepEqual(deleteClusterRequest(cluster, "dev"), {method:"DELETE", path:"clusters/dev"});
  }
  for (const value of ["", "dev ", "DEV", "cluster-uid", "other"]) {
    assert.throws(() => deleteClusterRequest({metadata}, value), /exact cluster name/);
  }
  assert.throws(() => deleteClusterRequest({metadata:{...metadata, name:"../other"}}, "../other"));
});

test("cluster deletion fails closed for missing identity, pending deletion or protection", () => {
  const metadata = {name:"dev", uid:"cluster-uid"};
  for (const cluster of [
    {metadata:{name:"dev"}}, {metadata:{...metadata, deletionTimestamp:"now"}},
    {metadata, status:{phase:"Deleting"}}, {metadata, spec:{deleteProtection:true}}
  ]) {
    assert.throws(() => deleteClusterRequest(cluster, "dev"));
  }
});
