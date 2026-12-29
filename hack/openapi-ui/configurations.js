// Only infrastructure inputs and verified resource identities belong in browser
// storage. Cluster forms can contain sensitive JSON and stay in the open dialog.
export function newDraft(name="") {
  return {id:crypto.randomUUID(),index:0,done:[],history:[],jobs:{},values:{
    name,issuerMode:"new",newOIDC:"",existingOIDC:"",roleMode:"new",prefix:"",
    networkMode:"new",stack:"",vpc:"",subnet:""
  }};
}

export function resources(draft) {
  const {values:v,done}=draft;
  return {name:v.name,oidc:v.issuerMode==="new"?v.newOIDC:v.existingOIDC,oidcUID:done[2]?.uid || "",
    prefix:v.prefix,stack:v.networkMode==="existing"?"":v.stack,stackID:done[4]?.uid || (v.networkMode==="stack"?v.stackID:"") || "",
    vpc:done[4]?.vpc || v.vpc,subnet:done[4]?.subnet || v.subnet};
}

export function prepared(draft) {
  const r=resources(draft);
  return !!(draft.done[4] && r.oidcUID && r.prefix && r.vpc && r.subnet && (!r.stack || r.stackID));
}

export function summary(draft) {
  const r=resources(draft);
  return [["OIDC configuration",r.oidc],["OIDC UID",r.oidcUID],["Role prefix",r.prefix],
    ["Worker profile",r.prefix && r.prefix+"-ROSA-Worker-Role"],["VPC",r.vpc],
    ["Private subnet",r.subnet],["Availability zone",draft.done[4]?.zone],
    ...(r.stack ? [["Network stack",r.stack],["Private zone",r.name+".hypershift.local"]] : [])];
}

export function migrate(old) {
  if (!old?.values?.name || !Array.isArray(old.done)) return;
  const draft=newDraft();
  for (const key of Object.keys(draft.values)) {
    if (typeof old.values[key]==="string") draft.values[key]=old.values[key];
  }
  draft.history=Array.isArray(old.history)?old.history.filter(v=>typeof v==="string"):[];
  // Retain references for a fresh verification, never inherit an approval or CLI job.
  for (const step of old.done.slice(0,5)) {
    if (!step?.ready) break;
    const {uid,vpc,subnet}=step;
    draft.done.push({ready:true,uid,vpc,subnet,message:"Imported selection. Verify before use."});
  }
  draft.index=draft.done.length;
  return draft;
}

export function configurationStore(target,storage) {
  const scope=JSON.stringify([target.endpoint,target.account,target.region,target.profile]);
  const prefix="infrastructure.v1."+scope+".";
  const legacy="guided.v1."+scope;
  const read=id=>{
    try {
      const d=JSON.parse(storage.getItem(prefix+id));
      if (d?.id===id && d.values && Array.isArray(d.done) && Array.isArray(d.history) && d.jobs &&
        Number.isInteger(d.index) && d.index>=0 && d.index<=5 && d.index<=d.done.length) {
        d.revision ??= 0; // Records saved before revision tracking.
        return d;
      }
    } catch { /* Ignore damaged records. Manual creation remains available. */ }
  };
  function save(draft) {
    if (!draft.values.name) return;
    // Only a new draft can create a record. A missing saved record was forgotten.
    const saved=read(draft.id);
    if (saved?.revision!==draft.revision) {
      throw new Error("Configuration changed in another tab. Open it again.");
    }
    if (saved && JSON.stringify(saved)===JSON.stringify(draft)) return;
    const revision=(draft.revision ?? 0)+1;
    storage.setItem(prefix+draft.id,JSON.stringify({...draft,revision}));
    draft.revision=revision;
  }
  function list() {
    const rows=[];
    for (let i=0;i<storage.length;i++) {
      const key=storage.key(i);
      if (!key?.startsWith(prefix)) continue;
      const d=read(key.slice(prefix.length));
      if (d) rows.push(d);
    }
    return rows.sort((a,b)=>a.values.name.localeCompare(b.values.name));
  }
  try {
    const draft=migrate(JSON.parse(storage.getItem(legacy)));
    if (draft) {
      save(draft);
      storage.removeItem(legacy);
    }
  } catch { /* Leave the legacy draft intact if it cannot be migrated. */ }
  function update(draft,result) {
    // A slow check must not recreate forgotten records or overwrite another tab's edits.
    const saved=read(draft.id);
    if (!saved || saved.revision!==draft.revision || JSON.stringify(resources(saved))!==JSON.stringify(resources(draft))) {
      throw new Error("Configuration changed in another tab. Open it again.");
    }
    recordCheck(draft,result);
    save(draft);
  }
  return {list,read,save,update,forget:id=>storage.removeItem(prefix+id)};
}

export function configurations() {
  return configurationStore(document.querySelector("#console").dataset,window.localStorage);
}

export async function local(path,body,signal) {
  const headers={"X-OpenAPI-Token":document.querySelector("#console").dataset.token};
  const options={headers,redirect:"error",signal};
  if (body) {
    headers["Content-Type"]="application/json";
    options.method="POST";
    options.body=JSON.stringify(body);
  }
  const response=await fetch("/local/"+path,options);
  if (!response.ok) throw Object.assign(new Error((await response.text()).trim()),{status:response.status});
  return response.json();
}

// A saved record is a convenience, never evidence that a resource is still usable.
export async function verify(draft,signal) {
  const result=await local("guided/check",{step:"verify",...resources(draft)},signal);
  if (result.ticket || (result.ready && !result.zone)) throw new Error("Could not verify the network. Refresh and retry.");
  return result;
}

export async function verifySaved(draft,signal) {
  let result;
  try {
    result=await verify(draft,signal);
  } finally {
    if (!signal?.aborted) configurations().update(draft,result);
  }
  return result;
}

export function recordCheck(draft,result) {
  draft.checked=Date.now();
  draft.ready=!!result?.ready;
  draft.claimedBy=result?.claimedBy;
  if (draft.ready) draft.done[4].zone=result.zone;
}
