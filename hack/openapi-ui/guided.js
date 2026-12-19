import {api, collection, el} from "./ui.js";

export const steps = [
  ["account", "Account & environment", "Check where your cluster and AWS resources will be created. The local server runs the Seaplane ROSA CLI with this identity."],
  ["configuration", "Cluster configuration", "Choose a name and a release channel. We’ll use the name to suggest resource names in the following steps."],
  ["oidc", "OIDC configuration", "Operators exchange tokens from this issuer for temporary AWS credentials. Use an unclaimed managed issuer or create one."],
  ["roles", "Operator roles", "Give OpenShift operators access to AWS using the selected issuer. These roles are separate from the account’s installer role."],
  ["network", "Network", "Choose where the workers will run. Create an HCP network or select an existing private subnet."],
  ["cluster", "Cluster", "Review the selected channel, issuer, role prefix and network before creating the hosted control plane."],
  ["pool", "Machine pool", "Add worker nodes in the verified subnet. The CLI derives the worker profile from the cluster’s role prefix."],
  ["access", "Cluster access", "Check progress and open the cluster details for conditions and diagnostics. Once ready, connect using the cluster creator’s AWS identity."]
];

export function newDraft() {
  return {index:0, done:[], history:[], jobs:{}, values:{
    name:"", channel:"", issuerMode:"new", newOIDC:"", existingOIDC:"", roleMode:"new", prefix:"",
    networkMode:"new", stack:"", vpc:"", subnet:"", pool:"workers", instance:"m5.xlarge", replicas:"2"
  }};
}

export function selection(draft) {
  const {index, values:v, done} = draft;
  const step = steps[index][0];
  return {step, name:v.name, channel:v.channel,
    oidc:v.issuerMode === "new" ? v.newOIDC : v.existingOIDC, oidcUID:done[2]?.uid || "",
    prefix:v.prefix, stack:v.networkMode === "new" ? v.stack : "",
    vpc:done[4]?.vpc || v.vpc, subnet:done[4]?.subnet || v.subnet, clusterUID:done[5]?.uid || "", poolUID:done[6]?.uid || "",
    pool:v.pool, instance:v.instance, replicas:Number(v.replicas),
    existing:(step === "oidc" && v.issuerMode === "existing") || (step === "roles" && v.roleMode === "existing")};
}

export function complete(draft, result) {
  if (!result?.ready || result.ticket) throw new Error("Verify this step first.");
  const {index, values:v} = draft;
  if (index === 1) {
    v.newOIDC ||= v.name.slice(0,10) + "-oidc";
    v.prefix ||= v.name;
    v.stack ||= v.name + "-vpc";
  }
  const {message,details,uid,vpc,subnet} = result;
  draft.done[index] = {ready:true,message,details,uid,vpc,subnet};
  if (index < steps.length - 1) draft.index++;
}

export function resourceName(input) {
  return {oidc:input.oidc, roles:input.prefix, network:input.stack || input.subnet, cluster:input.name, pool:input.name+"."+input.pool}[input.step];
}

export function remember(draft,input,source) {
  const name = resourceName(input);
  if (!name) return;
  const entry = [input.step,name,source].join(" · ");
  if (!draft.history.includes(entry)) draft.history.push(entry);
}

async function local(path,body,signal) {
  const headers = {"X-OpenAPI-Token":document.querySelector("#console").dataset.token};
  const options = {headers,redirect:"error",signal};
  if (body) {
    headers["Content-Type"]="application/json";
    options.method="POST";
    options.body=JSON.stringify(body);
  }
  const response = await fetch("/local/"+path, options);
  if (!response.ok) {
    const err = new Error((await response.text()).trim());
    err.status = response.status;
    throw err;
  }
  return response.json();
}

function mount() {
  const $ = selector => document.querySelector(selector);
  const target = $("#console").dataset;
  const form = $("#values");
  const field = key => form.elements.namedItem(key);
  const key = "guided.v1."+JSON.stringify([target.endpoint,target.account,target.region,target.profile]);
  let draft = newDraft();
  let controller, view, review, running = false, lookup, pollTimer, edits=0;
  try {
    const saved = JSON.parse(localStorage.getItem(key));
    if (saved && Array.isArray(saved.done) && Array.isArray(saved.history) && saved.jobs &&
        Number.isInteger(saved.index) && saved.index >= 0 && saved.index < steps.length && saved.index <= saved.done.length) {
      draft = {...saved,values:{...draft.values,...saved.values}};
    }
  } catch { /* A missing or unreadable draft starts a new walkthrough. */ }

  function save() {
    try {
      localStorage.setItem(key,JSON.stringify(draft));
      $("#saved").textContent="Saved in this browser";
    } catch { $("#saved").textContent="Browser storage unavailable"; }
    $("#draft-name").textContent=draft.values.name || target.region;
    $("#record ul").replaceChildren(...draft.history.map(item => el("li","",item)));
    $("#copy-list").disabled=!draft.history.length;
  }

  function error(message) {
    $("#error").textContent=message.charAt(0).toUpperCase()+message.slice(1);
    $("#error").hidden=!message;
  }

  function progress() {
    $("#steps").replaceChildren(...steps.map(([id,title],i) => {
      const completed = !!draft.done[i];
      const button=el("button",completed ? "complete" : "",el("span","",completed ? "✓" : i+1),title);
      if (i===draft.index) button.setAttribute("aria-current","step");
      if (completed) button.setAttribute("aria-label",title+" · Completed");
      button.disabled=running || i>draft.done.length;
      button.onclick=() => show(i);
      return button;
    }));
    $("#previous").hidden=draft.index===0;
    $("#previous").disabled=$("#restart").disabled=running;
    $("#inputs").disabled=running || !!draft.done[draft.index];
    $("#change").hidden=running || !draft.done[draft.index] || draft.index===0 || draft.index>=5 || !!draft.done[5];
    $("#reload").hidden=running || !!draft.done[draft.index];
    $("#running").hidden=!running;
  }

  function modes() {
    const v=draft.values;
    for (const [id,hidden] of Object.entries({
      "issuer-new":v.issuerMode!=="new","issuer-existing":v.issuerMode!=="existing",
      "stack-new":v.networkMode!=="new","vpc-existing":v.networkMode!=="existing"
    })) $("#"+id).hidden=hidden;
    for (const f of form.querySelectorAll("input,select")) f.disabled=!!f.closest("[hidden]");
  }

  function choices(select,placeholder,items,selected) {
    select.replaceChildren(new Option(placeholder,""),...items.map(([name,value])=>new Option(name,value)));
    select.value=selected;
    if (select.selectedIndex<0) select.selectedIndex=0;
  }

  async function subnets(signal) {
    lookup?.abort();
    lookup=new AbortController();
    const active=AbortSignal.any([signal,lookup.signal]);
    const vpc=draft.values.vpc;
    $("#subnet-options").replaceChildren();
    if (!/^vpc-[0-9a-f]{8}([0-9a-f]{9})?$/.test(vpc)) return;
    try {
      const entries=await local("aws/subnets?vpc="+vpc,null,active);
      if (!active.aborted) $("#subnet-options").replaceChildren(...entries.map(s=>new Option([s.name,s.zone,s.cidr].filter(Boolean).join(" · "),s.id)));
    } catch {
      if (!active.aborted) $("#lookup").textContent="Could not list subnets. Enter the private subnet ID.";
    }
  }

  async function discover(signal) {
    const v=draft.values;
    const step=steps[draft.index][0];
    const hint=$("#lookup");
    hint.textContent="";
    if (step==="configuration") {
      const data=await api("channels",{signal});
      if (signal.aborted) return;
      const channels=data.items || [];
      if (!v.channel) v.channel=channels.find(c=>c.name==="candidate-5.1")?.name || channels[0]?.name || "";
      choices(field("channel"),"Choose a channel",channels.map(c=>[c.name+(c.default?.version ? " · "+c.default.version : ""), c.name]),v.channel);
      v.channel=field("channel").value;
      if (!channels.length) hint.textContent="No channels available. Check access under Account.";
    }
    if (step==="oidc" && v.issuerMode==="existing") {
      const items=await collection("oidc_configs",signal);
      if (signal.aborted) return;
      const configs=items.filter(c=>c.spec?.type==="managed" && c.metadata?.uid && !c.metadata.deletionTimestamp &&
        !c.metadata.labels?.["seaplane.io/claimed-by-cluster-uid"] && c.status?.phase!=="Error");
      choices(field("existingOIDC"),"Choose a managed issuer",configs.map(c=>[c.metadata.name,c.metadata.name]),v.existingOIDC);
      v.existingOIDC=field("existingOIDC").value;
      if (!configs.length) hint.textContent="No unclaimed managed configs found. You can create one here.";
    }
    if (step==="roles" && v.roleMode==="existing") {
      const prefixes=await local("aws/role-prefixes",null,signal);
      if (signal.aborted) return;
      const usable=prefixes.filter(p=>!p.includes("/"));
      $("#prefix-options").replaceChildren(...usable.map(p=>new Option(p,p)));
      if (!usable.length) hint.textContent="No complete role sets without IAM paths were found. Create a new set or enter a known prefix.";
    }
    if (step==="network" && v.networkMode==="existing") {
      const items=await local("aws/vpcs",null,signal);
      if (signal.aborted) return;
      $("#vpc-options").replaceChildren(...items.map(n=>new Option([n.name,n.cidr,n.isDefault && "Default"].filter(Boolean).join(" · "),n.id)));
      await subnets(signal);
    }
    save();
  }

  function invalidate() {
    review=null;
    $("#preview").hidden=$("#execute").hidden=$("#next").hidden=true;
    $("#review").hidden=running || !!draft.done[draft.index] || draft.index===7;
    $("#outcome").replaceChildren();
    error("");
  }

  function command(text,access=false) {
    $("#preview").hidden=false;
    $("#command-title").textContent=access ? "Connect from a terminal" : "ROSA command";
    $("#command").textContent=text;
    $("#terminal").textContent=access ? "Run locally with ClusterAuthenticate access and oc installed. This writes a private kubeconfig and lists nodes. With a shared account, keep the console running and reuse the AWS file paths for later commands." :
      "The server will run this one command in "+target.account+" · "+target.region+". If you run it yourself, use the same credentials and click Refresh.";
  }

  function resultView(result) {
    review=result;
    const outcome=$("#outcome");
    outcome.className=result.ready ? "good" : "";
    outcome.replaceChildren(el("strong","",result.message));
    if (result.details?.length) {
      const list=el("ul","",...result.details.map(s=>el("li","",s)));
      const label=result.ready ? "View role names" : "Review role names, service accounts and policies";
      outcome.append(draft.index===3 ? el("details","",el("summary","",label),list) : list);
    }
    $("#review").hidden=true;
    $("#next").hidden=!result.ready||draft.index===7;
    if (result.ticket && result.command) {
      command(result.command);
      $("#execute").textContent=result.action;
      $("#execute").hidden=false;
    }
    if (draft.index===7 && result.ready && result.command) command(result.command,true);
  }

  async function check() {
    if (running||draft.done[draft.index]) return;
    controller?.abort();
    controller=new AbortController();
    const {signal}=controller;
    invalidate();
    $("#review").hidden=true;
    $("#outcome").className="";
    $("#outcome").textContent="Checking the selected resources…";
    try {
      const result=await local("guided/check",selection(draft),signal);
      if (!signal.aborted) resultView(result);
    } catch (e) {
      if (!signal.aborted) {
        invalidate();
        error(e.message);
      }
    }
  }

  function output(job) {
    const log=$("#output");
    log.hidden=!job.output&&!job.error;
    log.open=!!job.error||!job.done;
    log.querySelector("summary").textContent=job.error ? "Command failed · check the output" : job.done ? "CLI output" : "Live CLI output";
    const text=log.querySelector("pre");
    text.textContent=[job.output,job.error].filter(Boolean).join("\n");
    text.scrollTop=text.scrollHeight;
  }

  async function follow(ticket) {
    try {
      const job=await local("guided/status?ticket="+encodeURIComponent(ticket));
      if (!job) {
        draft.jobs[draft.index].done=true;
        remember(draft,selection(draft),"status unknown · verify manually");
        save();
        throw new Error("Command status unavailable. Refresh to check the remote resources before retrying.");
      }
      output(job);
      if (!job.done) {
        $("#running").textContent="Running ROSA · "+Math.max(0,Math.floor((Date.now()-Date.parse(job.started))/1000))+"s · You may return to this page later.";
        pollTimer=setTimeout(()=>follow(ticket),1200);
        return;
      }
      const input=selection(draft);
      const action=draft.jobs[draft.index].action;
      remember(draft,input,action+(job.error?" · failed, verify manually":" · command succeeded"));
      draft.jobs[draft.index].done=true;
      save();
      running=false;
      progress();
      await check();
    } catch (e) {
      running=false;
      progress();
      error(e.message);
    }
  }

  async function show(index,focus=true) {
    if (running) return;
    clearTimeout(pollTimer);
    controller?.abort();
    view?.abort();
    view=new AbortController();
    const {signal}=view;
    const [step,title,help]=steps[index];
    draft.index=index;
    save();
    const v=draft.values;
    $("#position").textContent="Step "+(index+1)+" of "+steps.length;
    $("#title").textContent=title;
    $("#explain").textContent=help+(step==="roles" ? " Selected issuer · "+selection(draft).oidc :
      step==="pool" ? " Subnet · "+selection(draft).subnet : "");
    $("#cluster-link").href="/#cluster/"+encodeURIComponent(v.name);
    for (const block of form.querySelectorAll("[data-step]")) block.hidden=block.dataset.step!==step;
    for (const f of form.querySelectorAll("[name]")) f.value=v[f.name] || "";
    if (step==="oidc" && v.existingOIDC) choices(field("existingOIDC"),"",[[v.existingOIDC,v.existingOIDC]],v.existingOIDC);
    modes();
    progress();
    invalidate();
    $("#output").hidden=true;
    $("#lookup").textContent="";
    if (focus) $("#title").focus({preventScroll:true});
    $("#steps [aria-current]").scrollIntoView({block:"nearest",inline:"nearest"});
    const job=draft.jobs[index];
    if (job && !job.done) {
      running=true;
      progress();
      invalidate();
      $("#running").textContent="Checking command status…";
      await follow(job.ticket);
      return;
    }
    if (job) local("guided/status?ticket="+encodeURIComponent(job.ticket),null,signal).then(j=>{if(j&&!signal.aborted)output(j)}).catch(()=>{});
    if (draft.done[index]) {
      if (step==="configuration") choices(field("channel"),"",[[v.channel,v.channel]],v.channel);
      resultView(draft.done[index]);
      return;
    }
    const revision=edits;
    try { await discover(signal); }
    catch (e) { if (!signal.aborted) $("#lookup").textContent=e.message+" Use Refresh to try again."; }
    if (revision===edits && !signal.aborted && !running && form.checkValidity()) await check();
  }

  form.onsubmit=event=>{event.preventDefault();if(!running && !draft.done[draft.index])check();};
  form.oninput=event=>{
    const f=event.target;
    if (running || draft.done[draft.index]) return;
    edits++;
    delete draft.jobs[draft.index];
    $("#output").hidden=true;
    controller?.abort();
    controller=new AbortController();
    draft.values[f.name]=f.value.trim();
    if (f.name==="vpc") {
      draft.values.subnet=field("subnet").value="";
      subnets(view.signal);
    }
    if (f.name==="roleMode") draft.values.prefix=f.value==="new"?draft.values.name:"";
    if (f.name==="networkMode") draft.values.vpc=draft.values.subnet="";
    invalidate();
    save();
    if (f.name.endsWith("Mode")) show(draft.index,false);
  };
  $("#review").onclick=()=>{if(form.reportValidity())check();};
  $("#reload").onclick=()=>show(draft.index,false);
  $("#previous").onclick=()=>show(draft.index-1);
  $("#next").onclick=()=>{
    if (!review?.ready||running) return;
    const next=draft.index+1;
    if (!draft.done[draft.index]) {
      if (!draft.jobs[draft.index]) remember(draft,selection(draft),"existing or created externally");
      complete(draft,review);
    }
    show(next);
  };
  $("#change").onclick=()=>{
    if (!confirm("Recheck this step and all later selections? Created resources will remain in the account.")) return;
    const index=draft.index;
    draft.done.length=index;
    for (let i=index;i<steps.length;i++) delete draft.jobs[i];
    show(index);
  };
  $("#execute").onclick=async()=>{
    if (running||!review?.ticket) return;
    const ticket=review.ticket;
    running=true;
    draft.jobs[draft.index]={ticket,action:review.action,done:false};
    save();
    progress();
    $("#running").textContent="Rechecking your selection…";
    $("#execute").hidden=true;
    $("#output").hidden=true;
    try {
      await local("guided/run",{ticket});
      await follow(ticket);
    } catch (e) {
      if (e.status===409) {
        delete draft.jobs[draft.index];
        save();
      }
      running=false;
      progress();
      invalidate();
      error(e.message+" Refresh to check the current state.");
    }
  };
  $("#restart").onclick=()=>{
    if (running||!confirm("Start a fresh draft? AWS and Seaplane resources will remain. Resource history is preserved.")) return;
    draft={...newDraft(),history:draft.history};
    show(0);
  };
  function copy(selector,get) {
    const button=$(selector), label=button.textContent;
    button.onclick=async()=>{
      try { await navigator.clipboard.writeText(get());button.textContent="Copied"; }
      catch { button.textContent="Copy unavailable"; }
      setTimeout(()=>{button.textContent=label;},1500);
    };
  }
  copy("#copy-command",()=>$("#command").textContent);
  copy("#copy-list",()=>[target.endpoint,target.account,target.region,...draft.history].join("\n"));
  show(draft.index,false);
}

if (typeof document !== "undefined") mount();
