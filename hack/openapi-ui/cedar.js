// The server supplies the schema. Recipes select actions, never invent new groups.
export const recipes = {
  "Read-only developer": {actions:["ReadOnly"]},
  "Cluster administrator": {actions:["ClusterAdmin", "DescribeCluster", "ListClusters"]},
  "Node pool scaling operator": {actions:["UpdateNodePool", "ScaleNodePool", "DescribeNodePool", "ListNodePools"]},
  "OIDC configuration reader": {actions:["ListOIDCConfigs", "DescribeOIDCConfig"]},
  "Team-scoped administrator": {actions:["ClusterAdmin", "DescribeCluster"], label:["Team", "platform"]},
  "Prevent deletion of production clusters": {effect:"forbid", actions:["DeleteCluster"], label:["Environment", "production"]},
  "Regional access administrator": {actions:["RegionalAttachmentAdmin"]}
};

export function category(id, action) {
  if (!action.resources) return "Action groups";
  if (/Label/.test(id)) return "Access labels";
  if (/NodePool/.test(id)) return "Node pools";
  if (/Cluster/.test(id)) return "Clusters";
  if (/OIDC/.test(id)) return "OIDC configs";
  if (/DNS/.test(id)) return "DNS reservations";
  if (/Polic|Attachment/.test(id)) return "Access management";
  return "Account";
}

// Check restrictions against every member of each selected group. A change to
// the selection must never silently discard a condition and broaden the grant.
export function selection(catalog, ids) {
  const members = Object.keys(catalog).filter(id => {
    const {resources, parents} = catalog[id];
    return resources && (ids.includes(id) || parents?.some(group => ids.includes(group)));
  });
  const targets = members.map(id => catalog[id].resources);
  const labelKinds = ["Cluster","NodePool","OIDCConfig","DNSReservation"];
  const can = {
    label: targets.every(kinds => kinds.every(k => labelKinds.includes(k))),
    requested: members.every(id => ["CreateCluster","CreateNodePool","CreateOIDCConfig","CreateDNSReservation","LabelResource"].includes(id)),
    cluster: !members.includes("CreateCluster") && targets.every(kinds => kinds.includes("Cluster") || kinds.includes("NodePool"))
  };
  return {can, members};
}

const dependencies = {
  ScaleNodePool:"UpdateNodePool", UpdateNodePoolVersion:"UpdateNodePool",
  UpdateClusterConfig:"UpdateCluster", UpdateClusterVersion:"UpdateCluster"
};

function advice(members, effect) {
  const warnings = [];
  if (members.some(id => /Polic|Attachment/.test(id) && !id.endsWith("Regional"))) {
    warnings.push("Managing policies and global attachments requires a global attachment. A regional attachment only applies to regional actions.");
  }
  if (effect === "forbid") warnings.push("A matching forbid overrides permits. It grants no permissions on its own.");
  else {
    for (const [action, base] of Object.entries(dependencies)) {
      if (members.includes(action) && !members.includes(base)) warnings.push(action + " also requires " + base + ".");
    }
    if (members.includes("CreateCluster")) warnings.push("Creating a cluster with an existing issuer or reservation also requires Describe on that resource.");
    if (!members.includes("ListClusters") && members.some(id => /Cluster|NodePool/.test(id))) {
      warnings.push("Browsing clusters and node pools in this console also needs ListClusters. Grant it separately if appropriate.");
    }
    if (members.includes("ScaleNodePool") && members.includes("UpdateNodePool")) {
      warnings.push("Scaling requires UpdateNodePool, which also allows other node pool edits.");
    }
    if (members.includes("CreateAttachment") || members.includes("CreateAttachmentRegional")) warnings.push("These actions allow delegating access to other principals.");
    if (members.some(id => ["LabelResource","UnlabelResource"].includes(id))) warnings.push("Changing access labels can change permissions.");
    if (members.some(id => id.startsWith("List") && id !== "ListLabelsForResource")) warnings.push("List permissions return entire collections without per-item Describe checks.");
  }
  return warnings;
}

const descriptions = {
  ReadOnly:"read customer resources", ClusterAdmin:"manage clusters", NodePoolAdmin:"manage node pools",
  DNSReservationAdmin:"manage DNS reservations", OIDCConfigAdmin:"manage OIDC configs",
  LabelAdmin:"change access labels", PolicyAdmin:"manage policies and attachments",
  RegionalAttachmentAdmin:"manage regional attachments", AllActions:"perform all customer resource actions",
  ClusterAuthenticate:"authenticate to clusters", UpdateClusterConfig:"change cluster configuration",
  UpdateClusterVersion:"change cluster versions", UpdateNodePoolVersion:"change node pool versions",
  ListLabelsForResource:"read access labels", LabelResource:"set access labels", UnlabelResource:"remove access labels",
  DescribeRoleDiscovery:"inspect AWS role mappings", ManageAccountFeatureGate:"manage account feature gates",
  CreateAttachmentRegional:"create regional attachments", ListAttachmentsRegional:"list regional attachments",
  DeleteAttachmentRegional:"delete regional attachments"
};
function describe(id) {
  if (descriptions[id]) return descriptions[id];
  return id.replace(/([a-z])([A-Z])/g,"$1 $2").replace(/(OIDC|DNS)([A-Z])/g,"$1 $2")
    .toLowerCase().replace("oidc","OIDC").replace("dns","DNS")
    .replace(/(cluster|pool|config|reservation|attachment)$/,"$1s").replace(/policy$/,"policies");
}
const quote = JSON.stringify;
const uid = id => "Seaplane::Action::" + quote(id);
const labelName = /^[a-zA-Z0-9](?:[-a-zA-Z0-9_.]{0,61}[a-zA-Z0-9])?$/;
const dnsName = /^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$/;

function labelCondition([key,value], requested) {
  const parts = key.split("/");
  if (!labelName.test(parts.pop()) || parts.length > 1 || (parts.length &&
      (parts[0].length > 253 || parts[0].split(".").some(part => !dnsName.test(part)))) ||
      key.startsWith("seaplane.io/") || typeof value !== "string" || (value && !labelName.test(value))) {
    throw new Error("Enter a customer label key and a valid label value. The seaplane.io/ prefix is reserved.");
  }
  const obj = requested ? "context.requestLabels" : "resource";
  return obj + ".hasTag(" + quote(key) + ") && " + obj + ".getTag(" + quote(key) + ") == " + quote(value);
}

export function statement(catalog, spec, target) {
  const {effect = "permit", actions, label, requested, cluster, region, hours} = spec;
  if (!["permit","forbid"].includes(effect) || !actions.length || actions.some(id => !Object.hasOwn(catalog,id))) {
    throw new Error("Select at least one action or group from the schema.");
  }
  const {can, members} = selection(catalog,actions);
  const conditions = [], details = [];
  if (cluster !== undefined) {
    if (!can.cluster) throw new Error("Cluster scope requires actions on an existing cluster or its node pools.");
    if (!/^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$/i.test(cluster)) throw new Error("Choose a cluster or enter its UID.");
    const id = [target.account, target.region, cluster].join("/");
    conditions.push("resource in Seaplane::Cluster::" + quote(id));
    details.push("within cluster " + cluster + " in " + target.region);
  }
  if (label) {
    if (!can.label) throw new Error("Resource labels require actions on individual customer resources. Use a separate policy for lists.");
    conditions.push(labelCondition(label,false));
    details.push("with label " + label[0] + "=" + quote(label[1]));
  }
  if (requested) {
    if (!can.requested) throw new Error("Requested labels apply only to resource creation and LabelResource.");
    conditions.push(labelCondition(requested,true));
    details.push("when the request sets " + requested[0] + "=" + quote(requested[1]));
  }
  if (region !== undefined) {
    if (!/^[a-z]{2}(-[a-z]+)+-\d+$/.test(region)) throw new Error("Enter a region such as us-east-1.");
    if (cluster && region !== target.region) throw new Error("The cluster is in " + target.region + ". Choose the same region.");
    conditions.push("context.region == " + quote(region));
    if (!cluster) details.push("in " + region);
  }
  if (hours) {
    const {weekdays, start, end} = hours;
    if (!Number.isInteger(start) || !Number.isInteger(end) || start < 0 || end > 24 || start >= end) {
      throw new Error("Choose a start hour before the end hour, within one UTC day.");
    }
    if (weekdays) conditions.push("context.requestTime.dayOfWeek >= 1 && context.requestTime.dayOfWeek <= 5");
    conditions.push("context.requestTime.hour >= " + start + " && context.requestTime.hour < " + end);
    details.push((weekdays ? "Monday–Friday" : "every day") + " from " + start + ":00 to " + end + ":00 UTC");
  }
  const scope = actions.length > 1 ? "in [\n    " + actions.map(uid).join(",\n    ") + "\n  ]" :
    (catalog[actions[0]].resources ? "== " : "in ") + uid(actions[0]);
  const when = conditions.length ? " when {\n  " + conditions.join(" &&\n  ") + "\n}" : "";
  const content = effect + "(\n  principal,\n  action " + scope + ",\n  resource\n)" + when + ";";
  const verbs = new Intl.ListFormat("en").format(actions.map(describe));
  const summary = "Attached identities " + (effect === "permit" ? "may " : "must not ") +
    verbs + (details.length ? " " + details.join(", ") : "") + ".";
  return {content, summary, warnings:advice(members,effect)};
}

// Reopen only our exact output. The equality check prevents lossy conversion
// of handwritten conditions, annotations, templates or comments.
export function fromStatement(catalog, content, target) {
  const match = content.match(/^(permit|forbid)\(\n  principal,\n  action /);
  if (!match) return;
  const spec = {effect:match[1], actions:Array.from(content.matchAll(/Seaplane::Action::"([A-Za-z0-9_]+)"/g), m => m[1])};
  for (const [_, object, key, value] of content.matchAll(/(resource|context\.requestLabels)\.getTag\("([^"]+)"\) == "([^"]*)"/g)) {
    spec[object === "resource" ? "label" : "requested"] = [key,value];
  }
  const cluster = content.match(/Seaplane::Cluster::"[^"]+\/([^/"]+)"/);
  if (cluster) spec.cluster = cluster[1];
  const region = content.match(/context.region == "([^"]+)"/);
  if (region) spec.region = region[1];
  const hours = content.match(/requestTime.hour >= (\d+) && context.requestTime.hour < (\d+)/);
  if (hours) spec.hours = {weekdays:content.includes("requestTime.dayOfWeek"),start:+hours[1],end:+hours[2]};
  try {
    if (statement(catalog,spec,target).content === content) return spec;
  } catch { /* Leave unfamiliar statements in Cedar mode. */ }
}
