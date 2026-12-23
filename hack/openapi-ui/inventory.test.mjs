import test from "node:test";
import assert from "node:assert/strict";
import suffixes from "./roles.json" with {type:"json"};
import {inventory, reviewDraft} from "./inventory.js";
import {selection} from "./guided.js";

const target={account:"123456789012"};
const root="arn:aws:iam::"+target.account+":";
const provider=root+"oidc-provider/issuer.example/demo";
const vpc="vpc-12345678", subnet="subnet-12345678", zone="us-east-1b";

function fixture() {
  const rolesRef=Object.fromEntries(Object.entries(suffixes).map(([field,s])=>[field,root+"role/demo-"+s]));
  const aws={rolesRef,cloudProviderConfig:{vpc,subnet:{id:subnet},zone}};
  const cluster={metadata:{uid:"c1",name:"live"},spec:{oidcConfigId:"i1",hostedCluster:{platform:{aws}}}};
  const issuer={metadata:{name:"issuer",uid:"i1"},spec:{type:"managed",issuerUrl:"https://issuer.example/demo"}};
  return {clusters:[cluster],issuers:[issuer],providers:[provider],
    roles:[{prefix:"demo",complete:true,worker:true,providers:[provider]}],
    profiles:[{prefix:"demo",matches:true}],vpcs:[{id:vpc}],subnets:[{id:subnet,vpc,zone}],
    stacks:[{id:"s1",name:"network",vpc,private:[subnet],internal:"demo",status:"CREATE_COMPLETE"}]};
}

function saved() {
  const d=reviewDraft({issuer:{name:"issuer",uid:"i1"},role:{prefix:"demo"},stack:{name:"network",internal:"demo",id:"s1"}});
  return {...d,done:[{},{},{uid:"i1"},{},{uid:"s1",vpc,subnet,zone}],index:5,checked:1,ready:true};
}

test("a fresh browser reconstructs a cluster and its exact AWS references",()=>{
  const data=inventory(target,fixture());
  assert.equal(data.rows.length,1);
  const [r]=data.rows;
  assert.equal(r.name,"live");
  assert.equal(r.status,"In use");
  assert.equal(r.prefix,"demo");
  assert.equal(r.stackID,"s1");
  assert.equal(r.oidc,"issuer");
  assert.equal(r.zone,zone);
  assert.equal(data.issuers[0].usable,false);
  assert.equal(data.roles[0].usable,false);
  assert.equal(data.networks[0].subnets[0].id,subnet);
  assert.equal(data.profiles[0].matches,true);
});

test("only exact references merge saved history, never reassign custom roles or a replaced stack",()=>{
  const d=saved();
  d.history.push("existing");
  const live=fixture();
  const data=inventory(target,live,[d]);
  assert.equal(data.rows.length,1);
  assert.equal(data.rows[0].draft.history[0],"existing");
  live.stacks[0].id="replacement";
  assert.equal(inventory(target,live,[d]).rows.length,2);
  live.stacks[0].id="s1";
  live.clusters[0].spec.hostedCluster.platform.aws.rolesRef.storageARN=root+"role/custom";
  const custom=inventory(target,live,[d]);
  assert.equal(custom.rows.length,2);
  assert.equal(custom.rows[0].prefix,"");
  assert.equal(custom.roles[0].usable,false);
  assert.equal(custom.rows[1].status,"In use");
});

test("after deletion a trusted issuer and roles suggest inputs without approving any steps",()=>{
  const live=fixture();
  live.clusters=[];
  const [r]=inventory(target,live).rows;
  assert.equal(r.status,"Unverified");
  assert.equal(r.source,"Suggested");
  const draft=reviewDraft(r.suggestion);
  assert.deepEqual(draft.done,[]);
  assert.deepEqual(draft.jobs,{});
  assert.equal(draft.index,0);
  draft.index=2;
  assert.equal(selection(draft).oidcUID,"i1");
  draft.index=4;
  assert.equal(selection(draft).stackID,"s1");
  assert.equal(selection(draft).existing,true);
  live.stacks.push({...live.stacks[0],id:"s2"});
  const [ambiguous]=inventory(target,live).rows;
  assert.equal(ambiguous.suggestion.stack,undefined);
  assert.equal(ambiguous.status,"Incomplete");
  live.roles[0].providers.push(root+"oidc-provider/other");
  assert.equal(inventory(target,live).rows.length,0);
});

test("partial access is unknown, while issuer claims still block reuse",()=>{
  const live=fixture();
  delete live.clusters;
  delete live.stacks;
  const [r]=inventory(target,live).rows;
  assert.equal(r.status,"Unknown");
  assert.equal(reviewDraft(r.suggestion).values.networkMode,"existing");
  assert.equal(inventory(target,live,[saved()]).rows[0].status,"Unknown");
  live.issuers[0].metadata.labels={"seaplane.io/claimed-by-cluster-uid":"c2"};
  const data=inventory(target,live);
  assert.equal(data.rows.length,0);
  assert.equal(data.issuers[0].usable,false);
  assert.equal(inventory(target,live,[saved()]).rows[0].status,"In use");
  const limited=inventory(target,{clusters:fixture().clusters});
  assert.equal(limited.rows[0].oidcUID,"i1");
  assert.equal(limited.rows[0].status,"In use");
});

test("saved readiness cannot survive a changed stack, missing worker or policy mismatch",()=>{
  const live=fixture();
  live.clusters=[];
  const current=()=>inventory(target,live,[saved()]).rows[0].status;
  assert.equal(current(),"Ready");
  live.stacks[0].private.unshift("subnet-other");
  assert.equal(current(),"Needs attention");
  live.stacks[0].private.shift();
  live.profiles[0].matches=false;
  assert.equal(current(),"Needs attention");
  live.profiles[0].matches=true;
  live.roles[0].providers=[];
  assert.equal(current(),"Needs attention");
  delete live.roles;
  assert.equal(current(),"Unknown");
});

test("choosing one resource does not select other resources by name",()=>{
  const network=reviewDraft({network:{id:vpc},subnet:{id:subnet}});
  assert.equal(network.values.subnet,subnet);
  assert.equal(network.values.networkMode,"existing");
  assert.equal(network.values.existingOIDC,"");
  assert.equal(network.values.prefix,"");
  const live=fixture();
  live.clusters=[];
  live.issuers[0].spec.type="unmanaged";
  assert.equal(inventory(target,live).rows.length,0);
});
