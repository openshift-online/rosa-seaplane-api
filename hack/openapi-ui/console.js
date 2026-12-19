import {renderedChanges} from "./changes.js";
import {setupCreate} from "./create.js";

const $ = selector => document.querySelector(selector);
const commonTabs = {configuration: "Configuration", conditions: "Conditions", json: "Raw JSON", rendered: "Rendered HyperShift"};
const clusterTabs = {overview: "Overview", pools: "Node pools", preflight: "Preflight checks", mirrors: "Image mirrors", ...commonTabs};
const poolTabs = {overview: "Overview", ...commonTabs};
const phases = {Ready: "green", Provisioning: "blue", WaitingForPlacement: "amber", WaitingForCluster: "amber", Deleting: "gray"};
const phaseOf = resource => resource.status?.phase || "Unknown";
const words = text => text.replace(/([a-z])([A-Z])/g, (_, a, b) => a + " " + b.toLowerCase());
let clusters, request, timer;

// Append API values as text, including error messages and raw JSON.
function el(tag, className, ...children) {
  const node = document.createElement(tag);
  node.className = className;
  node.append(...children.map(value => value === undefined || value === null || value === "" ? "—" : value));
  return node;
}

function link(text, href) {
  const node = el("a", "", text);
  node.href = href;
  return node;
}

function table(columns, rows) {
  const head = el("tr", "", ...columns.map(label => el("th", "", label)));
  const body = rows.map(row => el("tr", "", ...row.map(value => el("td", "", value))));
  return el("div", "scroll", el("table", "", el("thead", "", head), el("tbody", "", ...body)));
}

function age(timestamp) {
  const created = Date.parse(timestamp);
  if (!Number.isFinite(created)) return "—";
  const seconds = Math.max(0, (Date.now() - created) / 1000);
  const [unit, size] = [["d", 86400], ["h", 3600], ["m", 60], ["s", 1]].find(([, size]) => seconds >= size) || ["s", 1];
  const time = el("time", "", Math.floor(seconds / size) + unit);
  time.title = new Date(timestamp).toLocaleString();
  return time;
}

function badge(text, color = "gray") {
  return el("span", "badge " + color, text);
}

function phase(resource) {
  const value = phaseOf(resource);
  const result = el("div", "phase", badge(words(value), phases[value]));
  if (resource.status?.conditions?.some(c => c.type === "Degraded" && c.status === "True")) {
    result.append(badge("Degraded", "red"));
  }
  return result;
}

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

function facts(fields) {
  return el("dl", "panel facts", ...fields.map(([key, value]) => el("div", "", el("dt", "", key), el("dd", "", value))));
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
  if (pool) return rawJSON(resource.spec);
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
  return el("div", "configuration", summary, el("h2", "", "Saved configuration"), rawJSON(resource.spec));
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

function copyButton(getText) {
  const copy = el("button", "", "Copy JSON");
  copy.onclick = async () => {
    try {
      await navigator.clipboard.writeText(getText());
      copy.textContent = "Copied";
    } catch {
      copy.textContent = "Copy unavailable";
    }
    setTimeout(() => { copy.textContent = "Copy JSON"; }, 1800);
  };
  return copy;
}

function rawJSON(cluster) {
  const text = JSON.stringify(cluster, null, 2);
  return el("div", "raw", copyButton(() => text), el("pre", "", text));
}

function comparison(rows, headings) {
  const cell = value => value === undefined ? "—" : el("code", "", JSON.stringify(value));
  if (!rows.length) return el("p", "notice", "No differences.");
  const result = table(["Field", ...headings], rows.map(r => [el("code", "", r.path), cell(r.before), cell(r.after)]));
  result.querySelectorAll("tbody tr").forEach((row, i) => { row.dataset.kind = rows[i].kind; });
  return result;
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

async function api(path, {query = "", signal, body, method = body === undefined ? "GET" : "POST"} = {}) {
  const headers = {"X-OpenAPI-Token": $("#console").dataset.token};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const uncertain = "Could not confirm the write. Check the resource before trying again.";
  let response;
  try {
    response = await fetch("/api/v0/" + path + query, {method, signal, headers, body, redirect: "error"});
  } catch (e) {
    if (method !== "GET") throw new Error(uncertain);
    throw e;
  }
  if (!response.ok) {
    let message = await response.text();
    try {
      const status = JSON.parse(message);
      const causes = status.details?.causes?.map(c => [c.field, c.message].filter(Boolean).join(" · ")) || [];
      message = [status.message || message, ...causes].join("\n");
    } catch { /* Local proxy errors are text. */ }
    if (method !== "GET" && response.status >= 500) message += "\n" + uncertain;
    throw Object.assign(new Error(method + " /" + path + " returned " + response.status + " · " + message), {status: response.status});
  }
  // An empty or truncated success response must not prompt a second create.
  if (method !== "GET") return response.json().catch(() => null);
  return response.json();
}

// The list APIs return full objects, sorted here across all pages.
async function collection(path, signal, params = {}) {
  const items = [];
  while (true) {
    const query = new URLSearchParams({...params, limit: 100, offset: items.length});
    const page = await api(path, {signal, query: "?" + query});
    if (!page.items?.length) break;
    items.push(...page.items);
    if (items.length >= (page.total ?? 0)) break;
  }
  return items.sort((a, b) => a.metadata.name.localeCompare(b.metadata.name));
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
  if (active === "pools") {
    $("#new-pool").onclick = () => openCreate("nodepools", cluster);
    $("#pool-actions").hidden = false;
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
  $("#edit-actions").hidden = ["pools", "mirrors"].includes(active) || !!metadata.deletionTimestamp;
  edit.textContent = pool ? "Edit node pool" : "Edit cluster";
  edit.onclick = () => openCreate(pool ? "nodepools" : "clusters", pool ? cluster : null, resource);
}

async function refresh(navigating = false) {
  clearTimeout(timer);
  request?.abort();
  request = new AbortController();
  const {signal} = request;
  $("#refresh").disabled = true;
  if (navigating) $("#content").replaceChildren(el("p", "notice", "Loading…"));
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
  if (seconds && !document.hidden && !$("#create").open) timer = setTimeout(refresh, seconds * 1000);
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
document.addEventListener("visibilitychange", schedule);
window.onhashchange = () => { window.scrollTo(0, 0); refresh(true); };
if (location.hash.startsWith("#/")) location.replace("/swagger" + location.hash);
else refresh();
