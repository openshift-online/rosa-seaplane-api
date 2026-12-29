import {collection, el} from "./ui.js";
import {configurations, local, recordCheck, resources, summary, verify} from "./configurations.js";

export const steps = [
  ["account", "Account & environment", "Check the target for AWS and Seaplane resources. The local server runs ROSA with this identity."],
  ["configuration", "Naming", "Choose a name for this configuration. You’ll choose a release channel later in the cluster form."],
  ["oidc", "OIDC configuration", "Operators exchange tokens from this issuer for temporary AWS credentials. Use an unclaimed managed issuer or create one."],
  ["roles", "Operator roles", "Give OpenShift operators access to AWS using the selected issuer. These roles are separate from the account’s installer role."],
  ["network", "Network", "Choose where the workers will run. Create an HCP network or select an existing private subnet."],
  ["verify", "Summary", "Check the live resources before using this configuration. The cluster form lets you review and edit the request before submitting it."]
];

export function selection(draft) {
  const step=steps[draft.index][0];
  const v=draft.values;
  const input={step,...resources(draft),
    existing:(step==="oidc" && v.issuerMode==="existing") || (step==="roles" && v.roleMode==="existing") ||
      (step==="network" && v.networkMode==="stack")};
  if (step==="oidc" && v.issuerMode==="existing" && v.issuerUID) input.oidcUID=v.issuerUID;
  return input;
}

export function complete(draft, result) {
  if (!result?.ready || result.ticket) throw new Error("Verify this step first.");
  const {index, values:v} = draft;
  if (index === 1) {
    v.newOIDC ||= v.name.slice(0,10) + "-oidc";
    if (v.roleMode==="new") v.prefix ||= v.name;
    if (v.networkMode==="new") v.stack ||= v.name + "-vpc";
  }
  const {message,details,uid,vpc,subnet,zone} = result;
  draft.done[index] = {ready:true,message,details,uid,vpc,subnet,zone};
  if (index < steps.length - 1) draft.index++;
}

export function resourceName(input) {
  return {oidc:input.oidc, roles:input.prefix, network:input.stack || input.subnet}[input.step];
}

export function remember(draft,input,source) {
  const name = resourceName(input);
  if (!name) return;
  const entry = [input.step,name,source].join(" · ");
  if (!draft.history.includes(entry)) draft.history.push(entry);
}

// A failed status request leaves the command running until Refresh confirms its outcome.
export function pendingStep(draft) {
  return Object.keys(draft.jobs).map(Number).find(i=>!draft.jobs[i].done);
}

// The same dialog runs on the inventory page and above an open cluster form.
// Closing it leaves that form, including its advanced settings, in memory.
export function prepare(draft, useLabel="Create cluster") {
  const dialog=document.querySelector("#preparation");
  const $ = selector => dialog.querySelector(selector);
  const target=document.querySelector("#console").dataset;
  const form=$("#values");
  const field=key=>form.elements.namedItem(key);
  let controller, view, review, running=false, lookup, pollTimer, armTimer, edits=0;
  const locked=()=>running || pendingStep(draft)!==undefined;
  let used=false;
  const finished=new Promise(resolve=>{
    dialog.onclose=()=>{
      controller?.abort();
      view?.abort();
      clearTimeout(pollTimer);
      clearTimeout(armTimer);
      resolve(used?draft:null);
    };
  });

  function save() {
    $("#draft-name").textContent=draft.values.name || target.region;
    $("#record ul").replaceChildren(...draft.history.map(item => el("li","",item)));
    $("#copy-list").disabled=!draft.history.length;
    try {
      if (draft.done[1]) configurations().save(draft);
      $("#saved").textContent=draft.done[1]?"Saved in this browser":"";
      return true;
    } catch (e) {
      $("#saved").textContent=e instanceof DOMException ? "Browser storage unavailable" : e.message;
      return false;
    }
  }

  function error(message) {
    $("#setup-error").textContent=message.charAt(0).toUpperCase()+message.slice(1);
    $("#setup-error").hidden=!message;
  }

  function progress() {
    const busy=locked();
    $("#steps").replaceChildren(...steps.map(([id,title],i) => {
      const completed = !!draft.done[i];
      const button=el("button",completed ? "complete" : "",el("span","",completed ? "✓" : i+1),title);
      if (i===draft.index) button.setAttribute("aria-current","step");
      if (completed) button.setAttribute("aria-label",title+" · Completed");
      button.disabled=busy || i>draft.done.length;
      button.onclick=() => show(i);
      return button;
    }));
    $("#previous").hidden=draft.index===0;
    $("#previous").disabled=busy;
    $("#inputs").disabled=busy || !!draft.done[draft.index];
    $("#change").hidden=busy || !draft.done[draft.index] || draft.index===0 || draft.index>=5;
    $("#reload").hidden=running || !!draft.done[draft.index];
    $("#running").hidden=!running;
  }

  function modes() {
    const v=draft.values;
    for (const [id,hidden] of Object.entries({
      "issuer-new":v.issuerMode!=="new","issuer-existing":v.issuerMode!=="existing",
      "stack-new":v.networkMode!=="new","stack-existing":v.networkMode!=="stack","vpc-existing":v.networkMode!=="existing"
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
    if (step==="oidc" && v.issuerMode==="existing") {
      const items=await collection("oidc_configs",signal);
      if (signal.aborted) return;
      const configs=items.filter(c=>c.spec?.type==="managed" && c.metadata?.uid && !c.metadata.deletionTimestamp &&
        !c.metadata.labels?.["seaplane.io/claimed-by-cluster-uid"] && c.status?.phase!=="Error");
      const select=field("existingOIDC");
      choices(select,"Choose a managed issuer",configs.map(c=>[c.metadata.name,c.metadata.name]),v.existingOIDC);
      configs.forEach((c,i)=>select.options[i+1].dataset.uid=c.metadata.uid);
      if (v.issuerUID && select.selectedOptions[0]?.dataset.uid!==v.issuerUID) {
        select.value="";
        hint.textContent="The selected issuer changed or is no longer available. Choose an issuer again.";
      }
      v.existingOIDC=select.value;
      v.issuerUID=select.selectedOptions[0]?.dataset.uid || "";
      if (!configs.length) hint.textContent="No unclaimed managed configs found. You can create one here.";
    }
    if (step==="roles" && v.roleMode==="existing") {
      const prefixes=await local("aws/role-prefixes",null,signal);
      if (signal.aborted) return;
      const usable=prefixes.filter(p=>!p.includes("/"));
      $("#prefix-options").replaceChildren(...usable.map(p=>new Option(p,p)));
      if (!usable.length) hint.textContent="No complete role sets without IAM paths were found. Create a new set or enter a known prefix.";
    }
    if (step==="network" && v.networkMode==="stack") {
      const items=await local("aws/network-stacks",null,signal);
      if (signal.aborted) return;
      const stacks=items.filter(s=>["CREATE_COMPLETE","UPDATE_COMPLETE"].includes(s.status));
      const select=field("stackID");
      choices(select,"Choose an HCP stack",stacks.map(s=>[s.name+" · "+s.internal+".hypershift.local · "+s.vpc,s.id]),v.stackID);
      stacks.forEach((s,i)=>select.options[i+1].dataset.name=s.name);
      if (v.stackID && !select.value) hint.textContent="The selected stack changed or is unavailable. Choose a stack again.";
      else if (!stacks.length) hint.textContent="No complete HCP stacks found.";
      v.stackID=select.value;
      v.stack=select.selectedOptions[0]?.dataset.name || "";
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
    clearTimeout(armTimer);
    review=null;
    $("#preview").hidden=$("#execute").hidden=$("#next").hidden=true;
    $("#review-step").hidden=locked() || !!draft.done[draft.index] || draft.index===5;
    $("#outcome").replaceChildren();
    error("");
  }

  function command(text) {
    $("#preview").hidden=false;
    $("#command-title").textContent="ROSA command";
    $("#command").textContent=text;
    $("#terminal").textContent="The server will run this one command in "+target.account+" · "+target.region+". To run it yourself, use the same credentials and click Refresh.";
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
    $("#review-step").hidden=true;
    $("#next").hidden=!result.ready;
    $("#next").textContent=draft.index===5 ? useLabel+" →" : "Continue →";
    if (result.ticket && result.command) {
      command(result.command);
      $("#execute").textContent=result.action;
      // Review and Execute share a footer. Never accept a double-click as consent.
      $("#execute").disabled=true;
      $("#execute").hidden=false;
      armTimer=setTimeout(()=>{ $("#execute").disabled=false; },600);
    }
  }

  async function check() {
    if (locked()||draft.done[draft.index]) return;
    controller?.abort();
    controller=new AbortController();
    const {signal}=controller;
    invalidate();
    $("#review-step").hidden=true;
    $("#outcome").className="";
    $("#outcome").textContent="Checking the selected resources…";
    try {
      const result=draft.index===5 ? await verify(draft,signal) : await local("guided/check",selection(draft),signal);
      if (signal.aborted) return;
      if (draft.index===5) {
        recordCheck(draft,result);
        showSummary();
        if (!save()) return;
      }
      resultView(result);
    } catch (e) {
      if (!signal.aborted) {
        invalidate();
        if (draft.index===5) {
          recordCheck(draft,null);
          save();
          error(e.message+" Select a step to change its resources, then verify again.");
        } else error(e.message);
      }
    }
  }

  function showSummary() {
    $("#prepared-values").replaceChildren(...summary(draft).map(([label,value])=>
      el("div","",el("dt","",label),el("dd","",value))));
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
      const job=await local("guided/status?ticket="+encodeURIComponent(ticket),null,view.signal);
      if (view.signal.aborted) return;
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
      if (view.signal.aborted) return;
      running=false;
      progress();
      error(locked() ? e.message+" Refresh to resume checking the command." : e.message);
    }
  }

  async function show(index,focus=true) {
    if (running) return;
    index=pendingStep(draft) ?? index;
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
    $("#explain").textContent=help+(step==="roles" ? " Selected issuer · "+selection(draft).oidc : "");
    $("#zone-binding").textContent=v.name;
    if (step==="verify") showSummary();
    for (const block of form.querySelectorAll("[data-step]")) block.hidden=block.dataset.step!==step;
    for (const f of form.querySelectorAll("[name]")) f.value=v[f.name] || "";
    if (step==="oidc" && v.existingOIDC) choices(field("existingOIDC"),"",[[v.existingOIDC,v.existingOIDC]],v.existingOIDC);
    if (step==="network" && v.stackID) choices(field("stackID"),"",[[v.stack,v.stackID]],v.stackID);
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
      if (step==="account") draft.done[index].details=[target.arn];
      resultView(draft.done[index]);
      return;
    }
    const revision=edits;
    try { await discover(signal); }
    catch (e) { if (!signal.aborted) $("#lookup").textContent=e.message+" Use Refresh to try again."; }
    if (revision===edits && !signal.aborted && !running && form.checkValidity()) await check();
  }

  form.onsubmit=event=>{event.preventDefault();check();};
  form.oninput=event=>{
    const f=event.target;
    if (locked() || draft.done[draft.index]) return;
    edits++;
    delete draft.jobs[draft.index];
    $("#output").hidden=true;
    controller?.abort();
    controller=new AbortController();
    draft.values[f.name]=f.value.trim();
    if (f.name==="name" && draft.values.issuerMode==="new") draft.values.newOIDC="";
    if (f.name==="name" && draft.values.roleMode==="new") draft.values.prefix="";
    if (f.name==="name" && draft.values.networkMode==="new") draft.values.stack="";
    if (f.name==="vpc") {
      draft.values.subnet=field("subnet").value="";
      subnets(view.signal);
    }
    if (f.name==="roleMode") draft.values.prefix=f.value==="new"?draft.values.name:"";
    if (f.name==="existingOIDC") draft.values.issuerUID=f.selectedOptions[0]?.dataset.uid || "";
    if (f.name==="stackID") draft.values.stack=f.selectedOptions[0]?.dataset.name || "";
    if (f.name==="networkMode") {
      draft.values.vpc=draft.values.subnet=draft.values.stackID="";
      draft.values.stack=f.value==="new"?draft.values.name+"-vpc":"";
    }
    invalidate();
    save();
    if (f.name.endsWith("Mode")) show(draft.index,false);
  };
  $("#review-step").onclick=()=>{if(form.reportValidity())check();};
  $("#reload").onclick=()=>show(draft.index,false);
  $("#previous").onclick=()=>show(draft.index-1);
  $("#next").onclick=()=>{
    if (!review?.ready || locked() || !save()) return;
    if (draft.index===5) {
      used=true;
      dialog.close();
      return;
    }
    if (draft.index===1 && !draft.done[1]) {
      try {
        if (configurations().list().some(d=>d.id!==draft.id && d.values.name===draft.values.name)) {
          error("This name already exists. Resume the saved configuration or choose a new name.");
          return;
        }
      } catch {
        error("Enable browser storage to save infrastructure configurations.");
        return;
      }
    }
    const next=draft.index+1;
    if (!draft.done[draft.index]) {
      if (!draft.jobs[draft.index]) remember(draft,selection(draft),"existing or created externally");
      complete(draft,review);
    }
    show(next);
  };
  $("#change").onclick=()=>{
    if (locked()) return;
    if (!confirm("Recheck this step and all later selections? Created resources will remain in the account.")) return;
    const index=draft.index;
    draft.done.length=index;
    delete draft.ready;
    delete draft.checked;
    delete draft.claimedBy;
    for (let i=index;i<steps.length;i++) delete draft.jobs[i];
    show(index);
  };
  $("#execute").onclick=async()=>{
    if (locked()||!review?.ticket||$("#execute").disabled) return;
    const ticket=review.ticket;
    draft.jobs[draft.index]={ticket,action:review.action,done:false};
    if (!save()) {
      delete draft.jobs[draft.index];
      return;
    }
    running=true;
    progress();
    $("#running").textContent="Rechecking your selection…";
    $("#execute").hidden=true;
    $("#output").hidden=true;
    try {
      await local("guided/run",{ticket});
      if (!view.signal.aborted) await follow(ticket);
    } catch (e) {
      if (view.signal.aborted) return;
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
  $("#close-setup").onclick=()=>dialog.close();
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
  $("#record").open=false;
  dialog.showModal();
  show(draft.index,false);
  return finished;
}
