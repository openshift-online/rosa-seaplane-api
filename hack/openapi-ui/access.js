import {api, badge, el, link, table} from "./ui.js";
import {policyBuilder} from "./builder.js";
import {action, button, inspect, inventory, mount, reload, select, target} from "./manage.js";
import {attachmentWrite, detachRequest, forCaller, getPolicy, labelPatch, labelPath, policyWrite, resourceKinds, scopes} from "./resources.js";

const types = {custom:"Custom", managed:"Managed"};
const globalAndRegional = Object.keys(scopes);
const scopeList = (scope, signal) => api("authz/attachments?scope=" + scope, {signal});
const samePolicy = (a,b) => a.type === b.type && a.id === b.id;
const policyQuery = ({type, id}) => new URLSearchParams({type, id}).toString();

function policyEditor(policy, remove = false) {
  const route = location.hash;
  const fields = [];
  if (!policy) fields.push({key:"id", label:"Policy ID"});
  const submit = remove ? "Delete policy" : policy ? "Update policy" : "Create policy";
  action({
    title:policy ? submit + " · " + policy.id : "Create custom policy", submit, fields, current:policy,
    editor:remove ? undefined : (form, review) => policyBuilder(form, review, policy?.content),
    afterSave:policy ? undefined : saved => button("Attach policy", () => attachSelected(saved)),
    warning:remove ? "Detach this policy in every region first. Deleting a policy leaves its attachments in place and can block access. Only global and current-region attachments can be checked here." :
      policy ? "This change affects every principal attached to this policy." : "",
    build:values => policyWrite(values, policy, remove),
    check:remove ? async () => {
      const lists = await Promise.all(globalAndRegional.map(scope => scopeList(scope)));
      if (lists.some(list => list.items.some(a => samePolicy(a.policy, policy)))) {
        throw new Error("This policy still has attachments. Detach it before deleting.");
      }
    } : undefined,
    success:remove ? "Custom policy deleted." : "Custom policy saved.",
    refresh:remove ? () => {
      if (location.hash === route) history.replaceState(null, "", "#policies");
      reload();
    } : undefined
  });
}

function attach(policy, checkRevision) {
  const fields = policy ? [] : [
    {key:"type", label:"Policy type", options:types, value:"custom"},
    {key:"id", label:"Policy ID"}
  ];
  fields.push({key:"principalArn", label:"Principal ARN", hint:"Enter the full IAM user, role or exact STS session ARN. A user and a role in the same account have separate grants."},
    {key:"scope", label:"Scope", options:{regional:"Regional · " + target.region, global:"Global · all regions"}, value:"regional",
      hint:"Policy management and global attachment actions require global scope. A regional PolicyAdmin grant covers regional attachments only."});
  action({
    title:policy ? "Attach " + policy.type + " policy · " + policy.id : "Attach policy", submit:"Attach policy", fields,
    current:policy?.revision ? policy : undefined,
    warning:"Attachments follow the policy ID. Policy changes during or after review can change the principal’s access. Global attachments apply across regions. An STS attachment persists for the exact ARN until detached, even if a session name is reused.",
    build:values => attachmentWrite({...values, id:policy?.id ?? values.id, type:policy?.type ?? values.type}, target.account),
    check:checkRevision,
    success:"Policy attached."
  });
}

function attachSelected(policy) {
  attach(policy, async () => {
    const latest = await getPolicy(policy);
    if (!policy.revision || latest.revision !== policy.revision) {
      throw new Error("The selected policy changed. Refresh and review it again before attaching.");
    }
  });
}

function policyActions(policy) {
  const actions = el("div", "actions", button("Attach", () => attachSelected(policy)),
    link("Attachments", "#attachments?" + policyQuery(policy)));
  if (policy.type === "custom") {
    actions.append(button("Edit", () => policyEditor(policy)), button("Delete", () => policyEditor(policy, true), "danger"));
  }
  return actions;
}

async function policies(ctx) {
  const {params, tools, content, signal} = ctx;
  const type = params.get("type");
  const id = params.get("id");
  if (id) {
    tools.append(link("← All policies", "#policies"));
    const policy = await getPolicy({type,id}, signal);
    tools.append(el("strong", "", policy.id), badge(types[policy.type]), policyActions(policy),
      button("View JSON", () => inspect(policy.id, policy)));
    content.replaceChildren(el("pre", "cedar", policy.content), el("p", "section-note", "Revision · " + policy.revision));
    return;
  }
  const filter = select("Policy type", {"":"All types", ...types});
  tools.append(filter, button("Create policy", () => policyEditor(), "primary"));
  ctx.note.textContent = "Cedar policies describe permissions. Use Attachments to see which users, roles and sessions they apply to.";
  let items;
  try {
    ({items} = await api("authz/policies", {signal}));
  } catch (e) {
    if (e.status === 403) {
      const lookup = el("form", "actions");
      const name = el("input", "");
      name.placeholder = "Policy ID";
      name.setAttribute("aria-label", name.placeholder);
      name.required = true;
      filter.value = "custom";
      filter.options[0].disabled = true;
      lookup.append(filter, name, el("button", "", "Open policy"));
      lookup.onsubmit = event => {
        event.preventDefault();
        location.hash = "policies?" + policyQuery({type:filter.value, id:name.value.trim()});
      };
      tools.prepend(lookup);
    }
    throw e;
  }
  filter.onchange = inventory(ctx, ["Policy ID", "Type", "Owner account", "Actions"], items, p => [
    link(p.id, "#policies?" + policyQuery(p)),
    badge(types[p.type], p.type === "managed" ? "blue" : "gray"), p.ownerAccountId,
    policyActions(p)
  ], "policies", p => !filter.value || p.type === filter.value);
}

function detach(item) {
  action({
    title:"Detach policy · " + item.policy.id, submit:"Detach policy", current:item,
    warning:"This removes the selected attachment and can revoke access immediately, including your own.",
    build:() => detachRequest(item), success:"Policy detached."
  });
}

async function attachments(ctx) {
  const {params, tools, note, signal} = ctx;
  const policy = {id:params.get("id"), type:params.get("type")};
  const only = params.get("scope");
  const scope = select("Attachment scope", {"":"All scopes", ...scopes}, Object.hasOwn(scopes, only) ? only : "");
  scope.onchange = () => {
    params.set("scope", scope.value);
    location.hash = "attachments?" + params;
  };
  const caller = select("Principal filter", {"":"All principals", mine:"My caller"});
  const start = button("Attach policy", async () => {
    if (!policy.id) return attach();
    start.disabled = true;
    problem.textContent = "";
    try {
      const selected = await getPolicy(policy, signal);
      if (!signal.aborted) attachSelected(selected);
    } catch (e) {
      if (!signal.aborted) problem.textContent = e.message;
    } finally {
      start.disabled = false;
    }
  }, "primary");
  const problem = el("span", "problem");
  problem.setAttribute("role", "alert");
  tools.append(scope, caller, start, problem);
  if (policy.id) note.append("Showing " + policy.type + " policy " + policy.id + ". ", link("Clear policy filter", "#attachments"));
  else note.append("My caller matches the current ARN and its IAM role. A matching attachment alone does not establish effective permissions.");
  const requested = scope.value ? [scope.value] : globalAndRegional;
  const results = await Promise.allSettled(requested.map(s => scopeList(s, signal)));
  const items = [];
  results.forEach((result, index) => {
    if (result.status === "rejected") {
      note.append(el("p", "problem", scopes[requested[index]] + " attachments unavailable. " + result.reason.message));
    } else {
      items.push(...result.value.items);
    }
  });
  if (results.every(r => r.status === "rejected")) {
    ctx.content.replaceChildren();
    return;
  }
  caller.onchange = inventory(ctx, ["Principal ARN", "Policy", "Scope", "Actions"], items.filter(a => !policy.id || samePolicy(a.policy, policy)), a => [
    button(a.principalArn, () => inspect("Attachment · " + a.id, a), "as-link"),
    el("div", "actions", link(a.policy.id, "#policies?" + policyQuery(a.policy)), badge(types[a.policy.type])),
    a.scope === "regional" ? a.region : "Global", button("Detach", () => detach(a), "danger")
  ], "attachments", a => !caller.value || forCaller(target.arn, a.principalArn));
}

function changeLabel(path, labels, key, remove = false) {
  const fields = key ? [] : [{key:"key", label:"Label key"}];
  const value = key && labels[key];
  if (!remove) fields.push({key:"value", label:"Label value", optional:true, value, hint:"An empty string sets an empty label. Choose Remove to delete a key."});
  const submit = remove ? "Remove label" : "Set label";
  const caution = labels ? "A concurrent change to the same key after the last check can be overwritten. " :
    "This caller cannot read the labels. An existing value may be overwritten or removed without a comparison. ";
  action({
    title:submit + (key ? " · " + key : ""), submit, fields,
    current:key ? {[key]:value} : undefined,
    warning:caution + "Cedar can use these labels for authorization. Changing them can affect access immediately.",
    build:values => {
      if (!key && labels && Object.hasOwn(labels, values.key)) throw new Error("This key exists. Use Edit to review its current value.");
      return {path, method:"PATCH", body:labelPatch(key || values.key, remove ? null : values.value, labels)};
    },
    check:labels ? async draft => {
      const latest = await api(path);
      const name = Object.keys(JSON.parse(draft.body))[0];
      if (key ? latest[key] !== value : Object.hasOwn(latest, name)) {
        throw new Error("The label has changed. Refresh and review it again.");
      }
    } : undefined,
    success:remove ? "Label removed." : "Label saved."
  });
}

async function labels({params, tools, content, note, signal}) {
  const kind = params.get("kind") || "clusters";
  const name = params.get("name") || "";
  const type = select("Resource type", resourceKinds, kind);
  const input = el("input", "");
  input.placeholder = "Resource name";
  input.setAttribute("aria-label", input.placeholder);
  input.value = name;
  input.required = true;
  const choose = el("form", "actions", type, input);
  const submit = el("button", "", "Load labels");
  choose.append(submit);
  choose.onsubmit = e => {
    e.preventDefault();
    location.hash = "labels?" + new URLSearchParams({kind:type.value, name:input.value.trim()});
  };
  tools.append(choose);
  note.textContent = "Use the resource name, including cluster.pool for a node pool. These access labels are separate from worker labels and AWS tags.";
  if (!name) {
    content.replaceChildren(el("p", "notice", "Choose a resource to view or change its access labels."));
    return;
  }
  const path = labelPath(kind, name);
  note.prepend(el("strong", "", resourceKinds[kind] + " · " + name + ". "));
  const actions = el("div", "actions");
  tools.append(actions);
  // Keep the write target in sync with the loaded name, even during a slow lookup.
  choose.oninput = () => {
    const changed = type.value !== kind || input.value.trim() !== name;
    actions.hidden = content.hidden = changed;
  };
  let labels;
  try {
    labels = await api(path, {signal});
  } catch (e) {
    // Listing, setting and removing labels have independent permissions.
    if (e.status === 403) actions.append(
      button("Set label", () => changeLabel(path)),
      button("Remove label", () => changeLabel(path, null, null, true), "danger"));
    throw e;
  }
  actions.append(button("Set label", () => changeLabel(path, labels), "primary"));
  const pairs = Object.entries(labels).sort(([a],[b]) => a.localeCompare(b));
  content.replaceChildren(pairs.length ? table(["Key", "Value", "Actions"], pairs.map(([key,value]) => [
    key, value || '""', key.startsWith("seaplane.io/") ? "System label" : el("div", "actions",
      button("Edit", () => changeLabel(path,labels,key)), button("Remove", () => changeLabel(path,labels,key,true), "danger"))
  ])) : el("p", "notice", "No access labels on this resource."));
}

mount({policies:["Policies", policies], attachments:["Attachments", attachments], labels:["Resource labels", labels]});
