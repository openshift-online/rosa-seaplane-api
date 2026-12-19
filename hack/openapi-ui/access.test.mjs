import test from "node:test";
import assert from "node:assert/strict";
import {attachmentWrite, detachRequest, forCaller, labelPatch, labelPath, policyPath, policyWrite} from "./resources.js";
import {api} from "./ui.js";

const account = "123456789012";
const revision = "a401f1ed-a8a7-45ad-80db-99828e877771";
const current = {type:"custom", id:"dev", revision, content:"example"};
const principalArn = "arn:aws:iam::123456789012:user/dev";
const binding = {type:"custom", id:"dev", principalArn, scope:"regional"};

test("policy types have separate IDs, custom edits are revision guarded and managed policies are immutable", () => {
  assert.notEqual(policyPath("custom","dev"), policyPath("managed","dev"));
  assert.deepEqual(policyWrite(current), {path:"authz/policies", method:"POST", body:{id:"dev", content:"example"}});
  const path = "authz/policies/dev?type=custom";
  assert.deepEqual(policyWrite({content:"changed"},current), {method:"PUT", path, revision, body:{content:"changed"}});
  assert.deepEqual(policyWrite({},current,true), {method:"DELETE", path, revision});
  for (const bad of [{type:"managed"},{revision:""},{revision:undefined},{revision:"bad"}]) {
    assert.throws(() => policyWrite({content:"changed"}, {...current,...bad}));
    assert.throws(() => policyWrite({}, {...current,...bad}, true));
  }
  assert.throws(() => policyWrite({id:"../bad",content:"x"}));
  assert.throws(() => policyWrite({id:"bad",content:" "}));
});

test("attachment scope is explicit, ownership is server assigned and deletion keeps the selected revision", () => {
  assert.deepEqual(attachmentWrite({...binding, region:"extra"}, account), {
    path:"authz/attachments", method:"POST", body:{policy:{type:"custom",id:"dev"},principalArn,scope:"regional"}
  });
  assert.throws(() => attachmentWrite(binding,"000000000000"));
  assert.throws(() => attachmentWrite({...binding, scope:""}, account));
  assert.throws(() => attachmentWrite({...binding, principalArn:"arn:aws:iam::123456789012:root"}, account));
  assert.deepEqual(detachRequest({id:"a1", scope:"global", revision}), {method:"DELETE",path:"authz/attachments/a1?scope=global", revision});
  assert.throws(() => detachRequest({id:"a1", revision}));
});

test("My caller distinguishes exact users and sessions from grants on their IAM roles", () => {
  const role = "arn:aws:iam::123456789012:role/path/dev";
  const session = "arn:aws:sts::123456789012:assumed-role/dev/me";
  assert.ok(forCaller(principalArn, principalArn));
  assert.ok(forCaller(session, session));
  assert.ok(forCaller(session, role));
  assert.ok(!forCaller(principalArn, role));
  assert.ok(!forCaller(session, session + "2"));
  assert.ok(!forCaller(session, role.replace("123456789012","000000000000")));
});

test("labels use one safe resource segment and distinguish empty values from deletion", () => {
  assert.equal(labelPath("nodepools","dev.pool"),"nodepools/dev.pool/labels");
  assert.throws(() => labelPath("authz","dev"));
  assert.throws(() => labelPath("clusters",".."));
  assert.throws(() => labelPatch("seaplane.io/internal","bad"));
  assert.deepEqual(labelPatch("team", ""), {team:""});
  assert.deepEqual(labelPatch("team", null), {team:null});
});

test("the browser sends exactly one quoted If-Match and keeps conflict responses visible", async t => {
  const previous = globalThis.document;
  globalThis.document = {querySelector:() => ({dataset:{token:"test"}})};
  t.after(() => { globalThis.document = previous; });
  const call = t.mock.method(globalThis, "fetch", async () => new Response("conflict", {status:409}));
  const draft = detachRequest({id:"a1",scope:"regional",revision});
  await assert.rejects(api(draft.path, draft), /409.*conflict.*Refresh/);
  const [url, options] = call.mock.calls[0].arguments;
  assert.equal(url, "/api/v0/authz/attachments/a1?scope=regional");
  assert.equal(options.headers["If-Match"], '"' + revision + '"');
  assert.equal(options.body, undefined);
});
