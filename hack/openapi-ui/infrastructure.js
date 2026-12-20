import {age, badge, collection, copyButton, el, facts, link, table} from "./ui.js";
import {configurations, local, newDraft, prepared, verifySaved} from "./configurations.js";
import {prepare, steps} from "./guided.js";
import {inventory, reviewDraft} from "./inventory.js";

const $=selector=>document.querySelector(selector);
const target=$("#console").dataset;
const sources={
  clusters:["Clusters","clusters"],issuers:["OIDC configurations","oidc_configs"],
  roles:["IAM roles","aws/role-sets"],providers:["OIDC providers","aws/oidc-providers"],
  profiles:["Worker profiles","aws/worker-profiles"],vpcs:["VPCs","aws/vpcs"],
  subnets:["Subnets","aws/regional-subnets"],stacks:["CloudFormation stacks","aws/network-stacks"]
};
const colors={"In use":"blue",Ready:"green",Incomplete:"amber","Needs attention":"red"};
let selected, lookup, checking, store, tab="OIDC configs";
let live={},loading=true,failed=[];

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

function detail(text,note) {
  const d=el("div","",text || "—");
  if (note) d.append(el("small","",note));
  return d;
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
  if (!confirm("Forget “"+draft.values.name+"” and its local history? Live resources will still appear. Running commands will continue.")) return;
  store.forget(draft.id);
  selected=null;
  error();
  render();
}

function actions(row) {
  const {cluster,draft,owner,suggestion,status}=row;
  const buttons=[];
  if (cluster) buttons.push(link("View cluster","/#cluster/"+encodeURIComponent(cluster.metadata.name)));
  if (suggestion && store) buttons.push(button("Review suggestion",()=>setup(reviewDraft(suggestion))));
  if (draft && !owner) {
    if (status==="Ready") buttons.push(button("Create cluster",()=>create(draft),"primary"));
    else buttons.push(button("Resume setup",()=>setup(draft)));
    if (prepared(draft)) buttons.push(button("Verify",()=>check(draft)));
  }
  return el("div","heading",...buttons);
}

function inspect(row,data) {
  const {draft,cluster,suggestion}=row;
  const details=$("#inspect");
  const controls=el("div","heading");
  if (draft && prepared(draft) && !row.owner) controls.append(button("Review setup",()=>setup(draft)));
  if (draft) controls.append(button("Forget saved setup",()=>forget(draft),"danger"));
  const heading=el("div","heading",el("h2","",row.name),badge(row.source));
  const fields=[["OIDC configuration",row.oidc],["OIDC UID",row.oidcUID],["Role prefix",row.prefix],
    ["Worker profile",data.profiles.find(p=>p.prefix===row.prefix)?.prefix && row.prefix+"-ROSA-Worker-Role"],
    ["VPC",row.vpc],["Subnet",row.subnet],["Availability zone",row.zone]];
  if (row.stack) fields.push(["Network stack",row.stack],["Stack ID",row.stackID],["Private zone",(row.internal || row.name)+".hypershift.local"]);
  if (cluster) fields.push(["Cluster UID",cluster.metadata.uid]);
  else if (row.owner) fields.push(["Issuer claimed by",row.owner]);
  if (draft) fields.push(["Saved setup",draft.values.name],["Last check",draft.checked ? new Date(draft.checked).toLocaleString() : "Pending"]);
  details.replaceChildren(el("div","toolbar",heading,controls),facts(fields));
  if (suggestion) details.append(el("p","infra-note","The seven operator roles trust this issuer. "+
    (row.stack?"The private zone matches the role prefix. Confirm that this is the intended network.":"Choose a network when you review this setup.")));
  if (row.refs && Object.keys(row.refs).length) details.append(el("details","",el("summary","","Operator role ARNs"),facts(Object.entries(row.refs))));
  if (draft?.history.length) details.append(el("details","",el("summary","","Resource history"),
    el("ul","",...draft.history.map(s=>el("li","",s))),copyButton(()=>draft.history.join("\n"),"Copy list")));
}

function configurationsTable(data) {
  $("#infra-count").textContent=data.rows.length;
  const rows=data.rows.map(row=>{
    const {draft}=row;
    const name=button(row.name,()=>{
      selected=selected===row.key?null:row.key;
      render();
      if (selected) $("#inspect").scrollIntoView({block:"nearest"});
    },"inspect");
    name.setAttribute("aria-expanded",selected===row.key);
    name.title="Inspect configuration";
    const note=row.note || (draft && !row.cluster && (draft.checked ? age(new Date(draft.checked).toISOString()) : steps[draft.index][1]));
    const status=checking && checking===draft?.id?"Checking…":row.status;
    return [detail(name,row.source),row.oidc || row.oidcUID || "—",row.prefix || (Object.keys(row.refs || {}).length?"Custom roles":"—"),
      detail(row.stack || row.vpc,row.stack?row.vpc:row.zone),detail(badge(status,colors[status]),note),actions(row)];
  });
  const panel=$("#configurations");
  const content=table(["Configuration","OIDC","Role prefix","Network","Status","Actions"],rows);
  content.querySelectorAll("tbody tr").forEach((row,i)=>row.classList.toggle("selected",data.rows[i].key===selected));
  panel.replaceChildren(content);
  if (!rows.length) panel.append(el("div","notice",loading?"Discovering infrastructure…":
    "No configurations to show. Choose individual resources below or prepare a new setup."));
  const active=data.rows.find(r=>r.key===selected);
  $("#inspect").hidden=!active;
  if (active) inspect(active,data);
}

function individual(data) {
  const {issuers,roles,profiles,providers,networks,stacks,subnets}=data;
  const use=selection=>store && !loading ? button("Use in setup",()=>setup(reviewDraft(selection))) : "—";
  const claimed=owner=>live.clusters?.find(c=>c.metadata.uid===owner)?.metadata.name || "In use";
  const providerName=arn=>arn.split(":oidc-provider/").at(-1);
  function stackAction(stack) {
    const cluster=data.rows.find(r=>r.cluster && r.stackID===stack.id);
    if (cluster) return badge(cluster.name,"blue");
    return ["CREATE_COMPLETE","UPDATE_COMPLETE"].includes(stack.status) ? use({stack}) : "—";
  }
  const groups={
    "OIDC configs":["issuers",issuers,["Issuer","AWS provider","Role prefixes","Usage","Actions"],i=>{
      const matches=roles.filter(r=>r.matches.includes(i));
      const pair=matches.length===1 && data.rows.find(r=>r.suggestion?.issuer===i);
      return [detail(i.name,i.type),!live.providers?"Unknown":i.hasProvider?"Found":"Not found",
        !live.roles?"Unknown":matches.map(r=>r.prefix).join(", "),
        i.owner?badge(claimed(i.owner),"blue"):!live.clusters?"Unknown":i.usable?"Unclaimed":i.phase,
        i.usable?use(pair?.suggestion || {issuer:i}):"—"];
    }],
    "IAM roles":["roles",roles,["Prefix","Operator roles","Trusted issuer","Worker profile","Actions"],r=>{
      const pair=data.rows.find(row=>row.suggestion?.role===r);
      return [detail(r.prefix,r.owner && claimed(r.owner)),r.count+" / 7",
        !live.issuers?"Unknown":r.matches.map(i=>i.name).join(", ") || "No common match",
        !live.profiles?"Unknown":!r.worker?"Missing role":r.profile?.matches?"Matched":"Check profile",
        r.usable?use(pair?.suggestion || {role:r}):"—"];
    }],
    "Networks":["vpcs",networks,["VPC","CIDR","Subnets","HCP stacks","Actions"],n=>[
      detail(n.name || n.id,n.name && n.id),n.cidr,live.subnets?n.subnets.length:"Unknown",
      live.stacks?n.stacks.map(s=>s.name).join(", "):"Unknown",
      n.stacks.length===1 ? stackAction(n.stacks[0]):n.stacks.length?"Select a stack":use({network:n})
    ]],
    "Subnets":["subnets",subnets,["Subnet","VPC","Availability zone","CIDR","Actions"],s=>{
      const linked=stacks.filter(stack=>stack.vpc===s.vpc);
      const cluster=data.rows.find(r=>r.cluster && r.vpc===s.vpc && r.subnet===s.id);
      return [detail(s.id,s.name),s.vpc,s.zone,s.cidr,cluster?badge(cluster.name,"blue"):linked.length?"Select an HCP stack":use({network:{id:s.vpc},subnet:s})];
    }],
    "HCP stacks":["stacks",stacks,["Stack","Private zone","VPC","Private subnets","Actions"],s=>[
      detail(s.name,s.status),s.internal+".hypershift.local",s.vpc,s.private.join(", "),stackAction(s)
    ]],
    "AWS providers":["providers",providers,["OIDC provider","Seaplane issuer","Role prefixes"],arn=>[
      providerName(arn),live.issuers?issuers.filter(i=>i.provider===arn).map(i=>i.name).join(", "):"Unknown",
      live.roles?roles.filter(r=>r.providers?.includes(arn)).map(r=>r.prefix).join(", "):"Unknown"
    ]],
    "Worker profiles":["profiles",profiles,["Instance profile","Worker role"],p=>[
      p.prefix+"-ROSA-Worker-Role",p.matches?"Matched":"Check role"
    ]]
  };
  $("#resource-types").replaceChildren(...Object.entries(groups).map(([name,[source,items]])=>{
    const b=button(name+" · "+(live[source]?items.length:"—"),()=>{tab=name;individual(data);});
    b.setAttribute("aria-pressed",tab===name);
    return b;
  }));
  const [source,items,columns,display]=groups[tab];
  const empty=live[source]?"No matching resources found.":loading?"Discovering resources…":"Lookup unavailable. Check your permissions and refresh.";
  $("#resource-table").replaceChildren(items.length?table(columns,items.map(display)):el("div","notice",empty));
}

function render() {
  let drafts=[];
  try {drafts=store?.list() || [];} catch {store=null;}
  const warnings=[];
  if (!store) warnings.push("Browser storage unavailable. You can inspect live resources but cannot save a setup.");
  if (failed.length) warnings.push("Could not load "+failed.join(", ")+". Check your permissions or connection. Other results remain available.");
  $("#discovery-warning").hidden=!warnings.length;
  $("#discovery-warning").textContent=warnings.join(" ");
  $("#prepare").disabled=!store || !!checking;
  $("#discover").disabled=loading || !!checking;
  const data=inventory(target,live,drafts);
  configurationsTable(data);
  individual(data);
}

async function refresh() {
  lookup?.abort();
  lookup=new AbortController();
  const {signal}=lookup;
  loading=true;
  failed=[];
  live={};
  $("#updated").textContent="Discovering resources…";
  render();
  const active=AbortSignal.any([signal,AbortSignal.timeout(20000)]);
  await Promise.all(Object.entries(sources).map(async ([source,[label,path]])=>{
    try {
      const items=path.startsWith("aws/") ? await local(path,null,active) : await collection(path,active);
      if (signal.aborted) return;
      if (!Array.isArray(items)) throw new Error("Invalid inventory");
      live[source]=items;
    } catch {
      if (signal.aborted) return;
      failed.push(label);
    }
    // Keep cluster references visible even while AWS discovery is pending.
    if (source==="clusters" || source==="issuers") render();
  }));
  if (signal.aborted) return;
  loading=false;
  $("#updated").textContent="Updated "+new Date().toLocaleTimeString();
  render();
}

try {store=configurations();} catch {store=null;}
$("#prepare").onclick=()=>setup(newDraft());
$("#discover").onclick=()=>{error();refresh();};
window.addEventListener("pageshow",()=>refresh());
window.addEventListener("pagehide",()=>lookup?.abort());
window.addEventListener("storage",()=>render());
if (location.hash==="#prepare" && store) {
  history.replaceState(null,"","/infrastructure");
  setup(newDraft());
}
