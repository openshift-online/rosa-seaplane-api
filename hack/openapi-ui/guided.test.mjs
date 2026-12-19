import test from "node:test";
import assert from "node:assert/strict";
import {complete, newDraft, remember, selection, steps} from "./guided.js";

test("a review cannot advance the walkthrough until the resource is verified", () => {
  const d = newDraft();
  for (const result of [null, {ready:false}, {ready:true, ticket:"pending"}]) {
    assert.throws(() => complete(d,result), /Verify/);
    assert.equal(d.index,0);
    assert.deepEqual(d.done,[]);
  }
  complete(d,{ready:true});
  d.values.name="my-long-cluster";
  d.values.channel="candidate-5.1";
  complete(d,{ready:true});
  assert.equal(selection(d).oidc,"my-long-cl-oidc");
  assert.equal(d.values.prefix,d.values.name);
  assert.equal(d.values.stack,"my-long-cluster-vpc");
  assert.equal(selection(d).replicas,2);
  assert.equal(d.values.instance,"m5.xlarge");
});

test("resuming carries verified identities and network through to cluster access", () => {
  const d=newDraft();
  d.values.name="demo";
  for (const result of [{},{},{uid:"oidc-1"},{},{vpc:"vpc-1",subnet:"subnet-1"},{uid:"cluster-1"},{uid:"pool-1"}]) {
    complete(d,{ready:true,command:"one-time",...result});
  }
  const saved=JSON.stringify(d);
  assert.ok(!saved.includes("one-time"));
  const request=selection(JSON.parse(saved));
  assert.equal(request.step,"access");
  assert.equal(request.oidcUID,"oidc-1");
  assert.equal(request.vpc,"vpc-1");
  assert.equal(request.subnet,"subnet-1");
  assert.equal(request.clusterUID,"cluster-1");
  assert.equal(request.poolUID,"pool-1");
  assert.equal(d.index,steps.length-1);
});

test("existing selections ignore hidden creation fields and record repairs separately", () => {
  const d=newDraft();
  Object.assign(d.values,{issuerMode:"existing",newOIDC:"new",existingOIDC:"shared",roleMode:"existing",networkMode:"existing",stack:"unused"});
  d.index=2;
  const issuer=selection(d);
  assert.equal(issuer.oidc,"shared");
  assert.equal(issuer.existing,true);
  for (const item of ["existing","existing","Create AWS provider"]) remember(d,issuer,item);
  assert.deepEqual(d.history,["oidc · shared · existing","oidc · shared · Create AWS provider"]);
  d.index=3;
  assert.equal(selection(d).existing,true);
  d.index=4;
  assert.equal(selection(d).stack,"");
});
