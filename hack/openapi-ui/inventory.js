import suffixes from "./roles.json" with {type:"json"};
import {claim} from "./resources.js";
import {newDraft, prepared, resources} from "./configurations.js";

const single=items=>items.length===1 ? items[0] : undefined;
const canReuse=stack=>["CREATE_COMPLETE","UPDATE_COMPLETE"].includes(stack.status);
const internalName=name=>/^[a-z]([a-z0-9-]{0,16}[a-z0-9])?$/.test(name);

// Only collapse the role ARNs into a prefix when all seven, including their
// account and IAM path, match. Custom ARNs remain inspectable as supplied.
function rolePrefix(refs,account) {
  const root="arn:aws:iam::"+account+":role/";
  const arn=refs.ingressARN;
  if (!arn?.startsWith(root)) return "";
  const prefix=arn.slice(root.length,-suffixes.ingressARN.length-1);
  return Object.entries(suffixes).every(([key,suffix])=>refs[key]===root+prefix+"-"+suffix) ? prefix : "";
}

function clusterRow(cluster,account,issuers,stacks) {
  const {metadata:m,spec={}}=cluster;
  const aws=spec.hostedCluster?.platform?.aws || {};
  const {vpc,subnet,zone}=aws.cloudProviderConfig || {};
  const refs=aws.rolesRef || {};
  const uid=spec.oidcConfigId;
  const issuer=issuers.find(i=>uid && i.uid===uid);
  const stack=single(stacks.filter(s=>s.vpc===vpc && s.private.includes(subnet?.id)));
  return {key:"cluster/"+m.uid,name:m.name,cluster,owner:m.uid,status:"In use",source:"Cluster",
    oidc:issuer?.name,oidcUID:uid,prefix:rolePrefix(refs,account),refs,
    vpc,subnet:subnet?.id,zone,stack:stack?.name,stackID:stack?.id,internal:stack?.internal};
}

function sameConfiguration(r,row) {
  return r.oidcUID && r.oidcUID===row.oidcUID && r.prefix && r.prefix===row.prefix &&
    r.vpc && r.vpc===row.vpc && r.subnet && r.subnet===row.subnet &&
    (!r.stackID || r.stackID===row.stackID);
}

function localRow(draft,live,issuers,roles) {
  const r=resources(draft);
  const issuer=issuers.find(i=>r.oidcUID && i.uid===r.oidcUID);
  const row={...r,draft,key:"local/"+draft.id,source:"Saved",zone:draft.done[4]?.zone};
  const owner=issuer?.owner || live.clusters?.find(c=>r.oidcUID && c.spec?.oidcConfigId===r.oidcUID)?.metadata.uid ||
    (!live.issuers && draft.claimedBy);
  if (owner) return {...row,owner,status:"In use",note:"Issuer claimed"};
  if (!prepared(draft)) return {...row,status:"Incomplete"};
  if (!live.clusters || !live.issuers) return {...row,status:"Unknown"};
  const role=roles.find(s=>s.prefix===r.prefix);
  const network=live.subnets?.find(s=>s.vpc===r.vpc && s.id===r.subnet);
  if (!issuer?.usable || issuer.name!==r.oidc ||
      (live.providers && !issuer.hasProvider) ||
      (live.roles && (!role?.complete || !role.worker || !role.providers?.includes(issuer.provider))) ||
      (live.profiles && !live.profiles.some(p=>p.prefix===r.prefix && p.matches)) ||
      (live.vpcs && !live.vpcs.some(v=>v.id===r.vpc)) || (live.subnets && !network) ||
      (r.stackID && live.stacks && !live.stacks.some(s=>s.id===r.stackID && canReuse(s) &&
        s.internal===r.name && s.vpc===r.vpc && s.private[0]===r.subnet))) {
    return {...row,status:"Needs attention",note:"Check resources"};
  }
  if (!live.providers || !live.roles || !live.profiles || !live.subnets || !live.vpcs || (r.stackID && !live.stacks))
    return {...row,status:"Unknown"};
  if (!draft.checked || draft.claimedBy) return {...row,status:"Unverified"};
  return {...row,status:draft.ready?"Ready":"Needs attention"};
}

// Arrays are successful reads (including []); a missing source means its
// permissions or availability are unknown. Never infer ownership by name.
export function inventory(target,live,drafts=[]) {
  const {account}=target;
  const {clusters=[],stacks=[],providers=[],profiles=[],subnets=[],vpcs=[]}=live;
  const issuers=(live.issuers || []).map(({metadata:m,spec={},status})=>{
    const provider=spec.issuerUrl?.startsWith("https://") ?
      "arn:aws:iam::"+account+":oidc-provider/"+spec.issuerUrl.slice(8) : "";
    const owner=claim({metadata:m}) || clusters.find(c=>m.uid && c.spec?.oidcConfigId===m.uid)?.metadata.uid;
    return {name:m.name,uid:m.uid,provider,hasProvider:!!provider && providers.includes(provider),owner,
      usable:!!m.uid && !owner && !m.deletionTimestamp && spec.type==="managed" && status?.phase!=="Error",
      phase:m.deletionTimestamp?"Deleting":status?.phase,type:spec.type};
  });
  const rows=clusters.map(c=>clusterRow(c,account,issuers,stacks));
  const roles=(live.roles || []).map(s=>{
    const profile=profiles.find(p=>p.prefix===s.prefix);
    const matches=issuers.filter(i=>i.provider && s.providers?.includes(i.provider));
    const root="arn:aws:iam::"+account+":role/"+s.prefix+"-";
    const owner=rows.find(r=>Object.entries(suffixes).some(([field,suffix])=>r.refs[field]===root+suffix))?.owner;
    return {...s,owner,matches,profile,usable:!owner && s.complete && /^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/.test(s.prefix)};
  });
  for (const draft of drafts) {
    const r=resources(draft);
    const match=rows.find(row=>row.cluster && !row.draft && prepared(draft) && sameConfiguration(r,row));
    if (match) match.draft=draft;
    else rows.push(localRow(draft,live,issuers,roles));
  }
  // Common IAM trust is evidence for an issuer/role pairing. A stack
  // with the same private DNS name is just a suggestion for the operator.
  for (const role of roles) {
    const issuer=single(role.matches);
    if (!role.usable || !issuer?.usable || !issuer.hasProvider || role.providers.length!==1 ||
        rows.some(r=>r.oidcUID===issuer.uid && r.prefix===role.prefix)) continue;
    const stack=live.clusters && single(stacks.filter(s=>canReuse(s) && s.internal===role.prefix &&
      !rows.some(r=>r.cluster && r.vpc===s.vpc)));
    const unknown=!live.clusters || !live.profiles || !live.stacks || !live.vpcs || !live.subnets;
    const complete=role.worker && role.profile?.matches && stack &&
      vpcs.some(v=>v.id===stack.vpc) && subnets.some(s=>s.id===stack.private[0] && s.vpc===stack.vpc);
    rows.push({key:"pair/"+role.prefix,name:role.prefix,oidc:issuer.name,oidcUID:issuer.uid,prefix:role.prefix,
      status:unknown?"Unknown":complete?"Unverified":"Incomplete",
      source:"Suggested",note:"Review selection",suggestion:{issuer,role,stack},
      stack:stack?.name,internal:stack?.internal,stackID:stack?.id,vpc:stack?.vpc,subnet:stack?.private[0]});
  }
  const networks=vpcs.map(v=>({...v,subnets:subnets.filter(s=>s.vpc===v.id),stacks:stacks.filter(s=>s.vpc===v.id)}));
  return {rows,issuers,roles,networks,stacks,providers,profiles,subnets};
}

// Preselect inputs only. No step is approved, no job is scheduled, and no
// object is persisted until the user accepts the naming step.
export function reviewDraft({issuer,role,stack,network,subnet}={}) {
  const name=stack?.internal || role?.prefix || issuer?.name?.replace(/-oidc$/,"");
  const draft=newDraft(internalName(name || "")?name:"");
  const v=draft.values;
  v.issuerMode=v.roleMode=v.networkMode="existing";
  if (issuer) Object.assign(v,{existingOIDC:issuer.name,issuerUID:issuer.uid});
  if (role) v.prefix=role.prefix;
  if (stack) Object.assign(v,{networkMode:"stack",stack:stack.name,stackID:stack.id});
  else if (network) Object.assign(v,{vpc:network.id,subnet:subnet?.id || ""});
  return draft;
}
