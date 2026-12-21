import {age, api, badge, collection, comparison, copyButton, el, facts, link, phase, rawJSON, table} from "./ui.js";
import {setupCreate, verifyIdentity} from "./create.js";
import {action, button, inspect, inventory, mount, reload} from "./manage.js";
import {claim, deletable, getResource, registerRole, resourcePath} from "./resources.js";

const create = setupCreate({api, collection, comparison, copyButton, refresh:reload, schedule:() => {}});

function remove(kind, noun, item) {
  const name = item.metadata.name;
  const path = resourcePath(kind, name);
  action({
    title:"Delete " + noun + " · " + name, submit:"Delete " + noun,
    warning:"This requests permanent deletion of " + name + ". Check the account and UID before proceeding.",
    current:{name, uid:item.metadata.uid, spec:item.spec},
    build:() => ({path, method:"DELETE"}),
    check:async () => {
      const latest = await verifyIdentity(api, path, item);
      if (!deletable(latest)) throw new Error("A cluster has claimed this resource. Refresh to see the current state.");
    },
    success:"Deletion requested for " + name + "."
  });
}

function resources(kind, noun) {
  const oidc = kind === "oidc_configs";
  const base = oidc ? "#oidc" : "#dns";
  return async ctx => {
    if (ctx.params.has("name")) {
      ctx.tools.append(link("← All " + noun + "s", base));
      const item = await getResource(kind, ctx.params.get("name"), ctx.signal);
      ctx.tools.append(el("strong", "", item.metadata.name), phase(item));
      ctx.content.replaceChildren(facts([["UID", item.metadata.uid], ["Claimed by cluster UID", claim(item)]]), rawJSON(item));
      return;
    }
    ctx.tools.append(button("Create " + noun, () => create(kind), "primary"));
    const items = await collection(kind, ctx.signal);
    const columns = ["Name", "Phase", ...(oidc ? ["Type", "Issuer URL"] : ["Base domain", "Internal name"]), "Claim", "Age", "Actions"];
    inventory(ctx, columns, items, item => {
      const {metadata, spec, status = {}} = item;
      const name = link(metadata.name, base + "?" + new URLSearchParams({name:metadata.name}));
      const actions = el("div", "actions", link("Labels", "/access#labels?" + new URLSearchParams({kind, name:metadata.name})));
      if (deletable(item)) actions.append(button("Delete", () => remove(kind, noun, item), "danger"));
      else if (metadata.deletionTimestamp) actions.append("Deleting");
      return [name, phase(item), ...(oidc ? [spec?.type, spec?.issuerUrl] : [status.baseDomain, status.internalHostedClusterName]),
        claim(item) ? badge("Claimed", "blue") : "Unclaimed", age(metadata.creationTimestamp), actions];
    }, noun + "s");
  };
}

async function gates(ctx) {
  const account = await api("feature_gate", {signal:ctx.signal});
  const spec = account.spec || {};
  ctx.tools.append(el("strong", "", "Feature set"), badge(spec.featureSet || "Default", "blue"),
    button("View JSON", () => inspect("Account feature gates", account)));
  ctx.note.textContent = "Only explicit overrides are shown. Other gates follow the account feature set.";
  const entries = Object.entries(spec.featureGates || {}).sort(([a],[b]) => a.localeCompare(b));
  ctx.content.replaceChildren(entries.length ? table(["Feature gate", "Override"], entries.map(([name, value]) =>
    [name, value ? badge("Enabled", "green") : badge("Disabled")])) : el("p", "notice", "No explicit overrides."));
}

async function channels(ctx) {
  const {items} = await api("channels", {signal:ctx.signal});
  inventory(ctx, ["Channel", "Default version", "Release image"], items, c =>
    [c.name, c.default?.version, c.default?.image], "channels");
}

function register(configurationRevision) {
  action({
    title:"Register installer role", submit:"Register association",
    fields:[
      {key:"prefix", label:"Role prefix"},
      {key:"path", label:"IAM path", value:"/"},
      {key:"configurationRevision", label:"Configuration revision", value:configurationRevision,
        hint:"Use the revision from the installer role setup for this account and environment."}
    ],
    warning:"Complete the IAM role, trust policy, tags and managed policy setup first. Registration records the association without creating or validating AWS resources.",
    build:registerRole, success:"Installer role association registered."
  });
}

async function roles(ctx) {
  const {items} = await api("seaplane_discovery/role_policy_mapping", {signal:ctx.signal});
  const list = items.flatMap(item => item.spec.roles || []);
  ctx.note.textContent = "Select a role to inspect its service accounts and any installer setup instructions.";
  inventory(ctx, ["Role", "Kind", "AWS managed policies", "Actions"], list, role => [
    button(role.name, () => inspect(role.name, role), "as-link"), role.kind,
    role.managedPolicyArns?.join(", "), role.installerRole ?
      button("Register role", () => register(role.installerRole.configurationRevision)) : "—"
  ], "roles");
}

async function vpcs(ctx) {
  ctx.tools.append(button("Register role", () => register(), "primary"));
  ctx.note.textContent = "AWS discovery requires a registered installer role and regional support.";
  const {items} = await api("cloud_discovery/vpcs", {signal:ctx.signal});
  inventory(ctx, ["VPC ID", "CIDR block", "Default"], items, vpc =>
    [vpc.id, vpc.cidrBlock, vpc.isDefault ? "Yes" : "No"], "VPCs");
}

mount({
  oidc:["OIDC configs", resources("oidc_configs", "OIDC config")],
  dns:["DNS reservations", resources("dns_reservations", "DNS reservation")],
  gates:["Feature gates", gates],
  channels:["Release channels", channels],
  roles:["AWS roles", roles],
  vpcs:["VPCs", vpcs]
});
