import test from "node:test";
import assert from "node:assert/strict";
import {deletable, registerRole, segment} from "./resources.js";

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
  assert.throws(() => registerRole({...spec, path:"no-slash"}));
});
