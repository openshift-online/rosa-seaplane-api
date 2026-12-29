import test from "node:test";
import {newDraft, configurationStore, prepared} from "./configurations.js";
import assert from "node:assert/strict";
import {complete, pendingStep, remember, selection, steps} from "./guided.js";

test("a review cannot advance the walkthrough until the resource is verified", () => {
  const d = newDraft();
  for (const result of [null, {ready:false}, {ready:true, ticket:"pending"}]) {
    assert.throws(() => complete(d,result), /Verify/);
    assert.equal(d.index,0);
    assert.deepEqual(d.done,[]);
  }
  complete(d,{ready:true});
  d.values.name="my-long-cluster";
  complete(d,{ready:true});
  assert.equal(selection(d).oidc,"my-long-cl-oidc");
  assert.equal(d.values.prefix,d.values.name);
  assert.equal(d.values.stack,"my-long-cluster-vpc");
  assert.equal("channel" in selection(d),false);
});

test("resuming carries verified identities and network through to verification", () => {
  const d=newDraft();
  d.values.name="demo";
  for (const result of [{},{},{uid:"oidc-1"},{},{vpc:"vpc-1",subnet:"subnet-1",uid:"stack-1"}]) {
    complete(d,{ready:true,command:"one-time",...result});
  }
  const saved=JSON.stringify(d);
  assert.ok(!saved.includes("one-time"));
  const request=selection(JSON.parse(saved));
  assert.equal(request.step,"verify");
  assert.equal(request.oidcUID,"oidc-1");
  assert.equal(request.vpc,"vpc-1");
  assert.equal(request.subnet,"subnet-1");
  assert.equal(request.stackID,"stack-1");
  assert.ok(prepared(d));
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

function storage() {
  const values = new Map();
  return {
    get length() { return values.size; },
    key:i=>[...values.keys()][i], getItem:k=>values.get(k) ?? null,
    setItem:(k,v)=>values.set(k,v), removeItem:k=>values.delete(k)
  };
}

const target={endpoint:"https://test",account:"123456789012",region:"us-east-1",profile:"dev"};

test("a late guided save cannot replace another tab's edits or recreate a forgotten setup", () => {
  const data=storage();
  const first=configurationStore(target,data), second=configurationStore(target,data);
  const draft=newDraft("demo");
  first.save(draft);
  const other=second.read(draft.id);
  second.save(other); // Merely opening the setup leaves the first tab current.
  draft.values.prefix="new";
  first.save(draft);
  other.values.prefix="stale";
  assert.throws(()=>second.save(other),/another tab/);
  assert.equal(first.read(draft.id).values.prefix,"new");
  second.forget(draft.id);
  assert.throws(()=>first.save(draft),/another tab/);
  assert.equal(first.read(draft.id),undefined);
});

test("a saved command keeps its step locked until a terminal status is recorded", () => {
  const store=configurationStore(target,storage());
  const draft=newDraft("demo");
  for (let i=0;i<3;i++) complete(draft,{ready:true});
  draft.jobs[2]={ticket:"earlier",done:true};
  draft.jobs[3]={ticket:"roles",done:false};
  store.save(draft);
  const resumed=store.read(draft.id);
  assert.equal(pendingStep(resumed),3);
  assert.equal(resumed.jobs[pendingStep(resumed)].ticket,"roles");
  resumed.jobs[3].done=true;
  assert.equal(pendingStep(resumed),undefined);
});

test("infrastructure records are independent and scoped to the endpoint, account, region and profile", () => {
  const data=storage();
  const store=configurationStore(target,data);
  const a=newDraft("one"), b=newDraft("two");
  store.save(a);
  store.save(b);
  assert.deepEqual(store.list().map(d=>d.values.name),["one","two"]);
  for (const field of Object.keys(target)) {
    assert.equal(configurationStore({...target,[field]:"other"},data).list().length,0);
  }
  store.forget(a.id);
  assert.equal(store.read(a.id),undefined);
  assert.throws(()=>store.update(a,null),/another tab/);
  const edited=store.read(b.id);
  edited.values.prefix="changed";
  store.save(edited);
  assert.throws(()=>store.update(b,null),/another tab/);
  assert.equal(store.read(b.id).values.prefix,"changed");
});

test("import a previous walkthrough once, without cluster settings or execution tickets", () => {
  const data=storage();
  const legacy="guided.v1."+JSON.stringify(Object.values(target));
  const values={name:"demo",newOIDC:"demo-oidc",prefix:"demo",stack:"demo-vpc",channel:"candidate-5.1",pool:"workers"};
  const done=[{},{},{uid:"oidc-1"},{},{uid:"stack-1",vpc:"vpc-1",subnet:"subnet-1"},{uid:"cluster-1"}].map(r=>({...r,ready:true}));
  data.setItem(legacy,JSON.stringify({values,done,index:6,jobs:{2:{ticket:"secret"}},history:["created OIDC"]}));
  const store=configurationStore(target,data);
  const [d]=store.list();
  assert.ok(prepared(d));
  assert.equal(d.index,5);
  assert.equal(d.ready,undefined);
  assert.equal(selection(d).oidcUID,"oidc-1");
  assert.deepEqual(d.history,["created OIDC"]);
  assert.doesNotMatch(JSON.stringify(d),/candidate|workers|ticket|secret|cluster-1/);
  assert.equal(data.getItem(legacy),null);
  store.update(d,{ready:true,zone:"us-east-1b"});
  assert.equal(store.read(d.id).done[4].zone,"us-east-1b");
  store.update(d,{ready:false,claimedBy:"cluster-1"});
  assert.equal(store.read(d.id).ready,false);
  store.forget(d.id);
  assert.equal(configurationStore(target,data).list().length,0);
});
