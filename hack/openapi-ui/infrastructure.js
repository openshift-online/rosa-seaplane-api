import {age, badge, collection, copyButton, el, facts, link, table} from "./ui.js";
import {claim} from "./resources.js";
import {configurations, newDraft, prepared, resources, summary, verifySaved} from "./configurations.js";
import {prepare, steps} from "./guided.js";

const $=selector=>document.querySelector(selector);
let selected, lookup, issuers, clusters=[], checking;
let store;

function error(text="") {
  $("#error").hidden=!text;
  $("#error").textContent=text;
}

function button(label,fn,style="") {
  const b=el("button",style,label);
  b.onclick=fn;
  b.disabled=!!checking;
  return b;
}

function create(draft) {
  location.assign("/#create/"+encodeURIComponent(draft.id));
}

async function setup(draft) {
  error();
  const result=await prepare(draft);
  if (result) create(result);
  else refresh();
}

async function check(draft) {
  checking=draft.id;
  selected=draft.id;
  error();
  render();
  try {
    const result=await verifySaved(draft);
    if (!result.ready) error(result.message);
  } catch (e) {
    error(e.message);
  } finally {
    checking=null;
  }
  refresh();
}

function forget(draft) {
  if (!confirm("Forget “"+draft.values.name+"” and its local history? All AWS and Seaplane resources will remain. Running commands will continue.")) return;
  store.forget(draft.id);
  if (selected===draft.id) selected=null;
  error();
  render();
}

function state(draft) {
  const uid=resources(draft).oidcUID;
  const issuer=issuers?.find(o=>o.metadata.uid===uid);
  const cluster=clusters.find(c=>uid && c.spec?.oidcConfigId===uid);
  const owner=cluster?.metadata.uid || (issuer && claim(issuer)) || (!issuers && draft.claimedBy);
  if (checking===draft.id) return {label:"Checking…",color:"blue"};
  if (owner) return {label:"In use",color:"blue",owner,cluster};
  if (!prepared(draft)) return {label:"Incomplete",color:"amber"};
  if (issuers && (!issuer || issuer.metadata.deletionTimestamp || issuer.status?.phase==="Error"))
    return {label:"Needs attention",color:"red"};
  if (!draft.checked || draft.claimedBy) return {label:"Unverified",color:"gray"};
  return draft.ready ? {label:"Ready",color:"green"} : {label:"Needs attention",color:"red"};
}

function actions(draft,status) {
  const buttons=[];
  if (status.label==="Ready") buttons.push(button("Create cluster",()=>create(draft),"primary"));
  if (status.cluster) buttons.push(link("View cluster","/#cluster/"+encodeURIComponent(status.cluster.metadata.name)));
  if (!status.owner && status.label!=="Ready") buttons.push(button("Resume setup",()=>setup(draft)));
  if (prepared(draft)) buttons.push(button("Verify",()=>check(draft)));
  return el("div","heading",...buttons);
}

function inspect(draft) {
  const status=state(draft);
  const details=$("#inspect");
  const controls=el("div","heading");
  if (prepared(draft) && !status.owner) controls.append(button("Review setup",()=>setup(draft)));
  controls.append(button("Forget",()=>forget(draft),"danger"));
  const heading=el("div","heading",el("h2","",draft.values.name),badge(status.label,status.color));
  const history=el("details","",el("summary","","Resource history"),
    el("ul","",...draft.history.map(s=>el("li","",s))),
    copyButton(()=>draft.history.join("\n"),"Copy list"));
  details.replaceChildren(el("div","toolbar",heading,controls),
    facts([...summary(draft),["Last check",draft.checked ? new Date(draft.checked).toLocaleString() : "Pending"],
      ...(status.owner?[["Claimed by",status.cluster?.metadata.name || status.owner]]:[])]));
  if (draft.history.length) details.append(history);
}

function render() {
  const drafts=store.list();
  $("#prepare").disabled=!!checking;
  $("#infra-count").textContent=drafts.length;
  const rows=drafts.map(draft=>{
    const r=resources(draft);
    const status=state(draft);
    const name=button(r.name,()=>{
      selected=selected===draft.id?null:draft.id;
      render();
      if (selected) $("#inspect").scrollIntoView({block:"nearest"});
    },"inspect");
    name.setAttribute("aria-expanded",selected===draft.id);
    name.title="Inspect configuration";
    const note=status.owner ? "Claimed issuer" : prepared(draft) ?
      (draft.checked ? age(new Date(draft.checked).toISOString()) : "Verify to use") : steps[draft.index][1];
    return [name,r.oidcUID?r.oidc:"—",draft.done[3]?r.prefix:"—",draft.done[4]?r.vpc:"—",
      el("div","",badge(status.label,status.color),el("small","",note)),actions(draft,status)];
  });
  const inventory=$("#configurations");
  const content=table(["Configuration","OIDC","Role prefix","Network","Status","Actions"],rows);
  content.querySelectorAll("tbody tr").forEach((row,i)=>row.classList.toggle("selected",drafts[i].id===selected));
  inventory.replaceChildren(content);
  if (!rows.length) inventory.append(el("div","notice",el("h2","","No saved configurations"),
    "Prepare an issuer, IAM roles and a private network, or use resources you already have."));
  const active=drafts.find(d=>d.id===selected);
  $("#inspect").hidden=!active;
  if (active) inspect(active);
}

async function refresh() {
  lookup?.abort();
  lookup=new AbortController();
  const {signal}=lookup;
  render();
  if (!store.list().length) return;
  const [configs,available]=await Promise.allSettled([collection("oidc_configs",signal),collection("clusters",signal)]);
  if (signal.aborted) return;
  issuers=configs.value;
  clusters=available.value || [];
  if (!issuers && $("#error").hidden) error("Could not list OIDC claims. Status reflects the last individual check. Choose Verify to refresh it.");
  render();
}

try {
  store=configurations();
  $("#prepare").onclick=()=>setup(newDraft());
  window.addEventListener("pageshow",()=>refresh());
  if (location.hash==="#prepare") {
    history.replaceState(null,"","/infrastructure");
    setup(newDraft());
  }
} catch {
  $("#prepare").disabled=true;
  error("Browser storage is unavailable. You can still create a cluster manually from Clusters.");
}
