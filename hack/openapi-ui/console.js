import {age, api, badge, collection, comparison, copyButton, el, facts, link, phase, phaseOf, rawJSON, table, words} from "./ui.js";
import {shell} from "./shell.js";
import {renderedChanges} from "./changes.js";
import {setupCreate, verifyClusterDeletion} from "./create.js";
import {action, target} from "./manage.js";
import {clusterDeletionBlock, deleteClusterRequest} from "./resources.js";

const $ = selector => document.querySelector(selector);
const commonTabs = {configuration: "Configuration", conditions: "Conditions", json: "Raw JSON", rendered: "Rendered HyperShift"};
const clusterTabs = {overview: "Overview", pools: "Node pools", preflight: "Preflight checks", mirrors: "Image mirrors", shell: "Shell", ...commonTabs};
const poolTabs = {overview: "Overview", ...commonTabs};
let clusters, request, timer;

function checkResult(result) {
  if (result === "True") return badge("Passed", "green");
  if (result === "False") return badge("Failed", "red");
  return badge("Unknown");
}

function renderList() {
  if (!clusters) return;
  const query = $("#search").value.trim().toLowerCase();
  const filter = $("#phase").value;
  const rows = clusters.filter(c => c.metadata.name.toLowerCase().includes(query) && (!filter || filter === phaseOf(c)));
  let view;
  if (!clusters.length) {
    view = el("div", "empty", el("h2", "", "No clusters"), "This account has no clusters in the selected region.");
  } else if (!rows.length) {
    const clear = el("button", "", "Clear filters");
    clear.onclick = () => { $("#search").value = $("#phase").value = ""; renderList(); };
    view = el("div", "empty", "No clusters match these filters.", clear);
  } else {
    view = table(["Cluster name", "Phase", "Version", "Channel", "Preflight", "Age"], rows.map(c => [
      link(c.metadata.name, "#cluster/" + encodeURIComponent(c.metadata.name)), phase(c),
      c.status?.version, c.spec?.channel,
      c.status?.preflight ? checkResult(c.status.preflight.condition?.status) : "—",
      age(c.metadata.creationTimestamp)
    ]));
  }
  show($("#list"), view);
}

function deleteCluster(cluster) {
  const {name, uid} = cluster.metadata;
  const route = location.hash;
  action({
    title:"Delete cluster · " + name, submit:"Delete cluster",
    fields:[{key:"confirmation", label:"Type " + name + " to confirm deletion",
      hint:"This permanently deletes the cluster in account " + target.account + " (" + target.region + ")."}],
    warning:"Deleting this cluster is permanent. Check the account, region and cluster UID before proceeding.",
    current:{account:target.account, region:target.region, name, uid, phase:phaseOf(cluster)},
    build:({confirmation}) => deleteClusterRequest(cluster, confirmation),
    check:async ({path}) => {
      await verifyClusterDeletion(api, path, cluster);
      if (location.hash !== route) throw new Error("The selected cluster changed. Cancel and review it again.");
    },
    success:"Deletion requested for " + name + ". Cleanup runs in the background.",
    refresh:() => {
      if (location.hash === route) {
        history.replaceState(null, "", location.pathname + location.search);
        $("#details").hidden = true;
        window.scrollTo(0, 0);
      }
      refresh();
    }
  });
  schedule();
}

function overview(c) {
  const {metadata, spec, status = {}} = c;
  const endpoint = status.controlPlaneEndpoint;
  const fields = [
    ["Cluster UID", metadata.uid], ["Created", metadata.creationTimestamp && new Date(metadata.creationTimestamp).toLocaleString()],
    ["OpenShift version", status.version], ["Channel", spec?.channel],
    ["API endpoint", endpoint?.host && endpoint.host + (endpoint.port ? ":" + endpoint.port : "")],
    ["Base domain", status.baseDomain], ["Management cluster", status.placementRef?.managementCluster],
    ["Placement", status.placementRef?.name]
  ];
  return facts(fields);
}

function preflight({preflight}) {
  if (!preflight) return el("p", "notice", "No preflight results reported.");
  const {condition = {}, checks = []} = preflight;
  const summary = el("div", "aggregate", checkResult(condition.status), condition.message || condition.reason);
  const result = el("div", "", summary);
  if (checks.length) result.append(table(["Check", "Result", "Reason", "Message"],
    checks.map(c => [c.name, checkResult(c.result), c.reason, c.message])));
  return result;
}

function conditions({conditions = []}) {
  if (!conditions.length) return el("p", "notice", "No conditions reported.");
  return table(["Condition", "Status", "Reason", "Message", "Last change"],
    conditions.map(c => [c.type, c.status, c.reason, c.message, age(c.lastTransitionTime)]));
}

function nodePools(pools, base) {
  if (!pools.length) return el("p", "notice", "No node pools for this cluster.");
  return table(["Node pool", "Phase", "Instance type", "Version", "Current", "Desired"], pools.map(p => {
    const spec = p.spec?.nodePool;
    const scaling = spec?.autoScaling;
    return [link(p.metadata.name, base + "/pools/" + encodeURIComponent(p.metadata.name)), phase(p), spec?.platform?.aws?.instanceType, p.status?.version, p.status?.replicas,
      scaling ? scaling.min + "–" + scaling.max + " (auto)" : spec?.replicas];
  }));
}

async function configuration(resource, pool, signal) {
  const labels = link("Manage access labels →", "/access#labels?" + new URLSearchParams({
    kind:pool ? "nodepools" : "clusters", name:resource.metadata.name
  }));
  if (pool) return el("div", "configuration", labels, el("h2", "", "Saved configuration"), rawJSON(resource.spec));
  const [detail, gates] = await Promise.allSettled([
    api("clusters/" + encodeURIComponent(resource.metadata.name), {signal}), api("feature_gate", {signal})
  ]);
  const available = detail.value?.status?.eligibleChannels || {};
  const cfg = gates.value?.spec;
  const summary = facts([
    ["Release channel", resource.spec.channel],
    ["Eligible channels", detail.status === "rejected" ? "Unavailable" :
      Object.entries(available).map(([name, version]) => name + " (" + version + ")").join(", ") || "None reported"],
    ["Account feature set", cfg ? cfg.featureSet || "Default" : "Unavailable"],
    ["Explicit overrides", cfg ? Object.entries(cfg.featureGates || {}).map(([key, enabled]) =>
      key + " " + (enabled ? "on" : "off")).join(", ") || "None" : "Unavailable"]
  ]);
  return el("div", "configuration", summary, labels, el("h2", "", "Saved configuration"), rawJSON(resource.spec));
}

async function mirrors(cluster, signal) {
  const path = "clusters/" + encodeURIComponent(cluster.metadata.name) + "/image_mirrors";
  const {items} = await api(path, {signal});
  const ready = phaseOf(cluster) === "Ready" && !cluster.metadata.deletionTimestamp;
  function action(label, item, remove) {
    const button = el("button", remove ? "danger" : "", label);
    button.onclick = () => openCreate("image_mirrors", cluster, item, remove);
    return button;
  }
  const header = el("div", "aggregate", el("h2", "", "Digest mirrors"),
    ready ? action("Add mirror") : "Changes are available when the cluster is Ready.");
  const list = items.length ? table(["ID", "Source", "Mirrors", "Actions"], items.map(item =>
    [item.id, item.source, item.mirrors.join(", "), ready ?
      el("div", "mirror-actions", action("Edit", item), action("Delete", item, true)) : "—"])) :
    el("p", "notice", "No customer image mirrors.");
  return el("div", "panel", header, list);
}

async function renderedView(resource, pool, signal, cluster) {
  const path = pool ? "renderednodepools" : "renderedhostedclusters";
  let snapshot;
  try {
    snapshot = await api(path + "/" + encodeURIComponent(resource.metadata.name), {signal});
  } catch (e) {
    if (e.status !== 404) throw e;
    return el("p", "panel notice", "No rendered snapshot available. It may still be pending. Refresh to check again.");
  }
  if (!snapshot.spec) throw new Error("Missing spec in the rendered snapshot.");
  const rows = renderedChanges(resource, snapshot, pool, cluster);
  const changes = rows.filter(row => row.kind !== "Match");
  const count = el("span", "count", changes.length);
  const mode = el("select", "");
  mode.setAttribute("aria-label", "Compare fields");
  mode.add(new Option("Differences only", "changes"));
  mode.add(new Option("All fields", "all"));
  mode.value = $("#content .compare select")?.value || "changes";
  const list = el("div", "");
  mode.onchange = () => {
    const shown = mode.value === "all" ? rows : changes;
    count.textContent = shown.length;
    list.replaceChildren(comparison(shown, ["Requested", "Rendered"]));
  };
  mode.onchange();
  const info = el("div", "aggregate", el("h2", "", "Spec comparison"), count, mode,
    "Includes operator defaults and overrides. Snapshots can lag behind the saved request.");
  const columns = el("div", "pair",
    el("section", "", el("h2", "", "Saved Seaplane resource"), rawJSON(resource)),
    el("section", "", el("h2", "", "Rendered " + (pool ? "NodePool" : "HostedCluster")), rawJSON(snapshot)));
  return el("div", "compare", el("div", "panel", info, list), columns);
}

function show(container, view) {
  if (!container.firstChild?.isEqualNode(view)) container.replaceChildren(view);
}

async function render(signal) {
  const [, name, page, child, subpage] = location.hash.split("/");
  const cluster = clusters.find(c => encodeURIComponent(c.metadata.name) === name);
  const pool = page === "pools" && !!child;
  const base = "#cluster/" + name;
  const tab = pool ? subpage : page;
  const tabs = pool ? poolTabs : clusterTabs;
  const back = $("#back");
  back.href = pool ? base + "/pools" : "#";
  back.textContent = pool ? "← Node pools" : "← All clusters";
  $("#edit-actions").hidden = $("#pool-actions").hidden = true;
  $("#inventory").hidden = !!name;
  $("#details").hidden = $("#back").hidden = !name;
  $("h1").textContent = name ? cluster?.metadata.name || "Cluster not found" : "Clusters";
  document.title = $("h1").textContent + " · ROSA Seaplane";
  $("#summary").replaceChildren();
  if (!name) {
    $("#summary").append(el("span", "count", clusters.length));
    renderList();
    return;
  }
  const content = $("#content");
  if (!cluster) {
    $("#content .shell")?.dispose();
    $("#tabs").replaceChildren();
    content.replaceChildren(el("p", "notice", "This cluster is no longer in the list for this account."));
    return;
  }
  let resource = cluster;
  let pools;
  if (page === "pools") {
    const uid = cluster.metadata.uid;
    if (!uid) throw new Error("Cannot load node pools without a cluster UID.");
    pools = await collection("nodepools", signal, {clusterId: uid});
    if (signal.aborted) return;
    if (pool) {
      resource = pools.find(p => encodeURIComponent(p.metadata.name) === child);
      if (!resource) {
        $("#tabs").replaceChildren();
        content.replaceChildren(el("p", "notice", "Node pool not found in this cluster."));
        return;
      }
      $("h1").textContent = resource.metadata.name;
      document.title = resource.metadata.name + " · ROSA Seaplane";
    }
  }
  $("#summary").append(phase(resource));
  const active = Object.hasOwn(tabs, tab) ? tab : "overview";
  const nav = $("#tabs");
  const prefix = pool ? base + "/pools/" + child : base;
  if (!nav.childElementCount || nav.dataset.resource !== prefix) {
    nav.dataset.resource = prefix;
    nav.replaceChildren(...Object.entries(tabs).map(([id, title]) => link(title, prefix + "/" + id)));
  }
  for (const a of nav.children) a.setAttribute("aria-current", a.hash.endsWith("/" + active) ? "page" : "false");
  const {metadata, spec = {}, status = {}} = resource;
  let view;
  if (active === "shell") {
    const current = content.querySelector(".shell");
    if (current && current.dataset.uid === metadata.uid && !metadata.deletionTimestamp) return;
    current?.dispose();
    content.replaceChildren(shell(cluster));
    return;
  }
  if (active === "pools") {
    $("#new-pool").onclick = () => openCreate("nodepools", cluster);
    $("#pool-actions").hidden = phaseOf(cluster) === "Deleting";
    view = el("div", "panel", nodePools(pools, base));
  } else if (active === "overview" && pool) {
    const np = spec.nodePool || {};
    view = facts([["Cluster", link(cluster.metadata.name, base)], ["Node pool UID", metadata.uid],
      ["Current replicas", status.replicas], ["Desired replicas", np.autoScaling ?
        np.autoScaling.min + "–" + np.autoScaling.max + " (auto)" : np.replicas],
      ["Instance type", np.platform?.aws?.instanceType], ["OpenShift version", status.version],
      ["Subnet", np.platform?.aws?.subnet?.id], ["Created", age(metadata.creationTimestamp)]]);
  } else if (active === "overview") {
    view = overview(cluster);
  } else if (active === "mirrors") {
    view = await mirrors(cluster, signal);
  } else if (active === "rendered") {
    view = await renderedView(resource, pool, signal, cluster);
  } else if (active === "configuration") {
    view = await configuration(resource, pool, signal);
  } else if (active === "json") {
    view = rawJSON(resource);
  } else {
    view = el("div", "panel", active === "conditions" ? conditions(status) : preflight(status));
  }
  if (signal.aborted) return;
  if (active === "mirrors") content.replaceChildren(view);
  else show(content, view);
  const edit = $("#edit-resource");
  $("#edit-actions").hidden = ["pools", "mirrors"].includes(active) ||
    phaseOf(cluster) === "Deleting" || phaseOf(resource) === "Deleting";
  const blocked = pool ? "" : clusterDeletionBlock(cluster);
  $("#delete-note").textContent = blocked;
  $("#delete-cluster").hidden = pool || !!blocked;
  $("#delete-cluster").onclick = pool || blocked ? null : () => deleteCluster(cluster);
  edit.textContent = pool ? "Edit node pool" : "Edit cluster";
  edit.onclick = () => openCreate(pool ? "nodepools" : "clusters", pool ? cluster : null, resource);
}

async function refresh(navigating = false) {
  clearTimeout(timer);
  request?.abort();
  request = new AbortController();
  const {signal} = request;
  $("#refresh").disabled = true;
  if (navigating) {
    $("#content .shell")?.dispose();
    $("#content").replaceChildren(el("p", "notice", "Loading…"));
  }
  try {
    if (!navigating || !clusters) {
      clusters = undefined;
      const data = await collection("clusters", signal);
      if (signal.aborted) return;
      clusters = data;
      $("#updated").textContent = "Updated " + new Date().toLocaleTimeString();
    }
    await render(signal);
    if (signal.aborted) return;
    $("#error").hidden = true;
  } catch (error) {
    if (signal.aborted) return;
    $("#edit-actions").hidden = $("#pool-actions").hidden = true;
    $("#error").textContent = error.message;
    $("#error").hidden = false;
    // A failed inventory poll doesn't invalidate a shell. Its next command
    // verifies the selected cluster UID on the server before doing any work.
    if (!navigating && !clusters && $("#content .shell")) return;
    $("#content .shell")?.dispose();
    $("#content").replaceChildren();
    if (!clusters) {
      $("#list").replaceChildren();
      $("#summary").replaceChildren();
      $("#updated").textContent = "";
      $("#tabs").replaceChildren();
      $("h1").textContent = "Clusters";
      document.title = "Clusters · ROSA Seaplane";
    }
  } finally {
    if (!signal.aborted) {
      $("#refresh").disabled = false;
      schedule();
    }
  }
}

function schedule() {
  clearTimeout(timer);
  const seconds = Number($("#interval").value);
  if (seconds && !document.hidden && !$("#create").open && !$("#action").open) timer = setTimeout(refresh, seconds * 1000);
}

for (const value of ["Ready", "Provisioning", "WaitingForPlacement", "Deleting", "Unknown"]) {
  $("#phase").add(new Option(words(value), value));
}
const openCreate = setupCreate({api, collection, copyButton, refresh, schedule, comparison});
$("#new-cluster").onclick = () => openCreate("clusters");
$("#new-oidc").onclick = () => openCreate("oidc_configs");
$("#search").oninput = $("#phase").onchange = renderList;
$("#refresh").onclick = () => refresh();
$("#interval").onchange = schedule;
$("#action").addEventListener("close", schedule);
document.addEventListener("visibilitychange", schedule);
window.onhashchange = () => {
  if ($("#action").open) $("#action").requestClose();
  window.scrollTo(0, 0);
  refresh(true);
};
if (location.hash.startsWith("#/")) location.replace("/swagger" + location.hash);
else {
  const create = location.hash.match(/^#create\/([a-f0-9-]+)$/);
  if (create) {
    history.replaceState(null, "", "/");
    openCreate("clusters").select(create[1]);
  }
  refresh();
}
