import {api, collection} from "./ui.js";

// Only use API resource names and IDs as single path segments.
export function segment(name) {
  if (typeof name !== "string" || !/^[a-zA-Z0-9][a-zA-Z0-9._-]*$/.test(name)) throw new Error("Enter a valid resource name or ID.");
  return encodeURIComponent(name);
}

export function claim(resource) {
  return resource.metadata.labels?.["seaplane.io/claimed-by-cluster-uid"];
}

export function deletable(resource) {
  return !!resource.metadata.uid && !claim(resource) && !resource.metadata.deletionTimestamp;
}

export function clusterDeletionBlock(cluster) {
  if (!cluster.metadata?.uid) return "Cannot delete a cluster without a UID. Refresh the cluster list.";
  if (cluster.metadata.deletionTimestamp || cluster.status?.phase === "Deleting") return "Deletion is already in progress.";
  if (cluster.spec?.deleteProtection) return "Delete protection is on. Turn it off in Edit cluster → Lifecycle and upgrades first.";
  return "";
}

export function deleteClusterRequest(cluster, confirmation) {
  const blocked = clusterDeletionBlock(cluster);
  if (blocked) throw new Error(blocked);
  if (confirmation !== cluster.metadata.name) throw new Error("Type the exact cluster name to continue.");
  return {method:"DELETE", path:resourcePath("clusters", cluster.metadata.name)};
}

// Match seaplane-common.DeriveRole, including the root path.
export function validIAMPath(path) {
  return typeof path === "string" && path.length <= 512 && path.startsWith("/") && path.endsWith("/") &&
    path !== "//" && /^[\x21-\x7e]+$/.test(path) && !/[?*]/.test(path);
}

export function registerRole({prefix, path, configurationRevision}) {
  if (!/^[A-Za-z0-9_+=,.@-]+$/.test(prefix) || (prefix + "-HCP-ROSA-Installer-Role").length > 64) {
    throw new Error("Enter a valid installer role prefix.");
  }
  if (!validIAMPath(path)) {
    throw new Error("Use an IAM path such as / or /rosa/.");
  }
  if (!/^[a-f0-9]{64}$/.test(configurationRevision)) throw new Error("Enter the 64-character configuration revision from installer role setup.");
  return {method:"POST", path:"cloud_discovery/aws-probe-role-association",
    body:{metadata:{name:"installer"}, spec:{prefix, path, configurationRevision}}};
}

export const resourceKinds = {clusters:"Cluster", nodepools:"Node pool", oidc_configs:"OIDC config", dns_reservations:"DNS reservation"};

export function resourcePath(kind, name) {
  if (!Object.hasOwn(resourceKinds, kind)) throw new Error("Choose a resource type.");
  return kind + "/" + segment(name);
}

export function labelPath(kind, name) {
  return resourcePath(kind, name) + "/labels";
}

export async function getResource(kind, name, signal) {
  const item = await api(resourcePath(kind, name), {signal});
  if (item.metadata?.name !== name) throw new Error("The API returned a different resource. Refresh and try again.");
  return item;
}

// List and Describe have separate Cedar permissions. A detail link must work
// without first loading the account inventory or searching a list for the item.
export async function loadClusterView(name, page, child, signal) {
  if (!name) return {clusters:await collection("clusters", signal)};
  const cluster = await getResource("clusters", name, signal);
  if (page !== "pools") return {cluster};

  const uid = cluster.metadata.uid;
  if (!uid) throw new Error("Cannot load node pools without a cluster UID.");
  if (!child) return {cluster, pools:await collection("nodepools", signal, {clusterId:uid})};

  // The item endpoint takes the full cluster.pool name. Check the same parent
  // UID as the filtered list, even if a cluster was deleted and recreated.
  if (!child.startsWith(name + ".")) throw new Error("Node pool not found in this cluster.");
  const pool = await getResource("nodepools", child, signal);
  checkPoolParent(pool, cluster);
  return {cluster, pool};
}

export function checkPoolParent(pool, cluster) {
  if (!cluster.metadata.uid || pool.metadata.labels?.["seaplane.io/cluster-uid"] !== cluster.metadata.uid) {
    throw new Error("Node pool not found in this cluster.");
  }
}

export function labelPatch(key, value, labels) {
  if (typeof key !== "string" || key.startsWith("seaplane.io/")) throw new Error("Use a customer label key. The seaplane.io/ prefix is reserved.");
  const parts = key.split("/");
  const name = parts.pop();
  const valid = s => typeof s === "string" && /^[A-Za-z0-9](?:[-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$/.test(s);
  if (parts.length && (parts.length !== 1 || parts[0].length > 253 ||
      !parts[0].split(".").every(p => /^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$/.test(p)))) {
    throw new Error("Use a lowercase DNS prefix of up to 253 characters before the slash.");
  }
  if (!valid(name)) throw new Error("Use a 1–63 character label name with letters, digits, dots, underscores or hyphens. Start and end with a letter or digit.");
  if (value !== null && value !== "" && !valid(value)) throw new Error("Use a valid label value of up to 63 characters, or leave it empty.");
  if (labels && value !== null && !Object.hasOwn(labels, key) &&
      Object.keys(labels).filter(k => !k.startsWith("seaplane.io/")).length >= 50) {
    throw new Error("A resource may have at most 50 customer labels.");
  }
  return {[key]:value};
}

function policyRef(type, id) {
  if (!["custom","managed"].includes(type) || typeof id !== "string" || !/^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(id)) {
    throw new Error("Use a custom or managed policy ID of up to 128 characters with letters, digits, dot, underscore or hyphen.");
  }
  return {type, id};
}

export function policyPath(type, id) {
  const ref = policyRef(type, id);
  return "authz/policies/" + segment(ref.id) + "?type=" + ref.type;
}

export async function getPolicy({type, id}, signal) {
  const policy = await api(policyPath(type, id), {signal});
  if (policy.type !== type || policy.id !== id) throw new Error("The API returned a different policy. Refresh and try again.");
  return policy;
}

function revisionOf(item) {
  if (!/^[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12}$/i.test(item.revision) || !/[1-9a-f]/i.test(item.revision)) {
    throw new Error("Missing or invalid revision. Refresh before continuing.");
  }
  return item.revision;
}

export function policyWrite({id, content}, current, remove = false) {
  if (current && current.type !== "custom") throw new Error("Managed policies are read-only.");
  if (!remove && (!content.trim() || new TextEncoder().encode(content).length > 65536)) {
    throw new Error("Enter a Cedar statement up to 64 KiB.");
  }
  if (!current) {
    policyRef("custom", id);
    return {path:"authz/policies", method:"POST", body:{id, content}};
  }
  const path = policyPath(current.type, current.id);
  const revision = revisionOf(current);
  if (remove) return {path, revision, method:"DELETE"};
  if (content === current.content) throw new Error("Change the policy before reviewing.");
  return {path, revision, method:"PUT", body:{content}};
}

export const scopes = {regional:"Regional", global:"Global"};

export function attachmentWrite({id, type, scope, principalArn}, account) {
  const parts = /^arn:aws:(?:iam::(\d{12}):(?:role|user)\/[\w+=,.@/-]+|sts::(\d{12}):assumed-role\/[\w+=,.@-]+\/[\w+=,.@-]+)$/.exec(principalArn);
  if (!parts || (parts[1] || parts[2]) !== account) throw new Error("Use an IAM user, role or exact STS assumed-role session ARN in this account.");
  if (!Object.hasOwn(scopes, scope)) throw new Error("Select the attachment scope.");
  return {path:"authz/attachments", method:"POST", body:{policy:policyRef(type, id), principalArn, scope}};
}

export function detachRequest(item) {
  if (!Object.hasOwn(scopes, item.scope)) throw new Error("Missing attachment scope.");
  return {path:"authz/attachments/" + segment(item.id) + "?scope=" + item.scope,
    revision:revisionOf(item), method:"DELETE"};
}

// STS session ARNs omit the IAM role path. This identifies matching bindings,
// not effective access, which also depends on the Cedar policy and resource.
export function forCaller(arn, principal) {
  if (arn === principal) return true;
  const session = /^arn:aws:sts::(\d{12}):assumed-role\/([^/]+)\/[^/]+$/.exec(arn);
  return !!session && principal.startsWith("arn:aws:iam::" + session[1] + ":role/") &&
    principal.split("/").pop() === session[2];
}
