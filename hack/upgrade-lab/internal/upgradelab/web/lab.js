"use strict";

const $ = id => document.getElementById(id);
const clockFormat = new Intl.DateTimeFormat([], {hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false});
const versionOrder = new Intl.Collator(undefined, {numeric: true});
const millisecondsPerDay = 86_400_000;
let state = {channels: [], clusters: [], policies: {}, settings: {}};
let currentTab = "fleet";
let selectedCluster = "";
let clusterBaseline;
let releases = [];
let loadedReleaseChannel = "";
let loadedSourceMode = "";
let releaseRequest = 0;
let releaseSignature = "";
let publishingRelease = false;
let fleetSignature = "";
let toastTimer;
let detailSignature = "";
let stateRequest = 0;
let renderedRequest = 0;
let csrfToken = "";
const pendingControls = new WeakSet();
let provisioning = false;
let provisionDefault;
let resetting = false;
let monitoringRequest = 0;
let alertSignature = "";
let metricSignature = "";
let rolloutSignature = "";
let policySignature = "";
let policyDirty = false;
let metrics = [];

function el(tag, value = "", className = "") {
  const node = document.createElement(tag);
  node.textContent = value;
  if (className) node.className = className;
  return node;
}

function badge(text, variant = "") {
  return el("span", text, variant ? "badge " + variant : "badge");
}

function cell(row, value, className = "") {
  const td = el("td", "", className);
  if (value instanceof Node) td.append(value);
  else td.textContent = value;
  row.append(td);
  return td;
}

function button(label, className, handler) {
  const control = el("button", label, className);
  control.type = "button";
  control.addEventListener("click", handler);
  return control;
}

function csv(value) { return value.split(",").map(item => item.trim()).filter(Boolean); }

function displayTime(timestamp) {
  const value = new Date(timestamp);
  if (value.getUTCFullYear() > 2000) return clockFormat.format(value);
  return "—";
}

function notify(message, failed = false) {
  const toast = $("toast");
  toast.textContent = message;
  toast.classList.toggle("bad", failed);
  toast.hidden = false;
  if (toast.showPopover) {
    toast.setAttribute("popover", "manual");
    if (!toast.matches(":popover-open")) toast.showPopover();
  }
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => {
    if (toast.hidePopover && toast.matches(":popover-open")) toast.hidePopover();
    toast.hidden = true;
  }, failed ? 7500 : 3600);
}

async function request(path, data) {
  const options = data === undefined ? {} : {
    method: "POST",
    headers: {"Content-Type": "application/json", "X-Lab-CSRF-Token": csrfToken},
    body: JSON.stringify(data),
  };
  const response = await fetch(path, options);
  if (!response.ok) {
    const body = await response.text();
    let message = body;
    try { message = JSON.parse(body).error || body; } catch { /* plain HTTP error */ }
    throw new Error(message.trim() || response.statusText);
  }
  if (path === "/lab/state") csrfToken = response.headers.get("X-Lab-CSRF-Token") || "";
  return response.json();
}

function updateActionControl(control) {
  const form = control.form?.id;
  const blockedByReplay = ["policy", "rollout-policy", "advance-date", "new-release"].includes(form) && state.replaying > 0;
  const canRecover = control !== $("recover") || state.clusters.some(row => row.name === selectedCluster && row.faultTriggered);
  const waitingForRelease = form === "new-release" && (publishingRelease || !selectedReleaseTargets().length);
  control.disabled = pendingControls.has(control) || !state.ready || blockedByReplay || !canRecover || waitingForRelease;
}

async function perform(data, control) {
  if (control) {
    if (pendingControls.has(control)) return false;
    pendingControls.add(control);
    control.disabled = true;
  }
  try {
    const result = await request("/lab/action", data);
    notify(result.message);
    try {
      await refreshState();
    } catch (error) {
      // The next poll retries the read. The action has already been accepted.
      notify("Saved. Refresh failed. " + error.message, true);
    }
    return true;
  } catch (error) {
    notify(error.message, true);
    return false;
  } finally {
    if (control) {
      pendingControls.delete(control);
      updateActionControl(control);
    }
  }
}

function fillChannelOptions(select, preferred = "stable-4.20") {
  const names = state.channels.map(channel => channel.name);
  const signature = names.join(",");
  if (select.dataset.options === signature) return;
  const previous = select.value;
  select.replaceChildren(...names.map(name => new Option(name, name)));
  select.value = names.includes(previous) ? previous : names.includes(preferred) ? preferred : names[0] || "";
  select.dataset.options = signature;
}

function channelRow(name) { return state.channels.find(channel => channel.name === name); }

async function refreshState() {
  const id = ++stateRequest;
  const next = await request("/lab/state");
  if (id < renderedRequest) return;
  renderedRequest = id;
  if (state.runId && state.runId !== next.runId) {
    provisionDefault = undefined;
    monitoringRequest++;
    metrics = [];
    alertSignature = metricSignature = "";
    drawMetrics();
    drawAlerts([]);
    showMonitoringError("alert-error", "");
    showMonitoringError("metric-error", "");
    $("prometheus-link").hidden = true;
    rolloutSignature = "";
    policySignature = "";
    policyDirty = false;
    if ($("details").open) $("details").close();
    if ($("timing").open) $("timing").close();
  }
  state = {...next, channels: next.channels || [], clusters: next.clusters || [], policies: next.policies || {}};
  renderState();
}

function updateProvisionButton() {
  $("provision").querySelector("button").disabled = provisioning || !state.ready || state.replaying > 0;
}

function renderState() {
  $("clock-time").textContent = state.ready ? displayTime(state.now) : "Starting…";
  $("clock-toggle").textContent = state.paused ? "Resume" : "Pause";
  $("clock-toggle").disabled = !state.ready;
  $("clock-step").disabled = !state.ready;
  $("fleet-size").textContent = state.ready ? state.clusters.length : "—";
  $("stable").textContent = state.ready ? state.stable : "—";
  $("slots").textContent = state.ready ? state.slotsUsed + " / " + state.settings.slots : "—";
  $("revision").textContent = state.revision ? "r" + state.revision : "—";
  $("fleet-meta").textContent = state.maxFleet ? "Local capacity · " + state.maxFleet : "Simulated clusters";
  $("stable-meta").textContent = "Clusters with no active upgrade";
  $("revision-meta").textContent = state.dayOffset ? state.dayOffset + " day regional offset" : "Immediate day offset";
  $("catalog-date").textContent = state.catalogDate || "—";
  if (state.capturedAt && state.ready) $("snapshot-note").textContent = "Cincinnati seed · " +
    new Date(state.capturedAt).toLocaleDateString(undefined, {month: "short", day: "numeric", year: "numeric", timeZone: "UTC"}) + " · amd64";
  const banner = state.error || state.sourceError || (state.replaying ? "Replaying " + state.replaying + " remaining actions" : "");
  $("banner").textContent = banner;
  $("banner").hidden = !banner;
  $("export").hidden = !state.actionCount;
  $("reset-open").disabled = !state.ready || resetting;
  const count = $("provision").elements.count;
  count.max = state.maxFleet || 99;
  if (state.settings.defaultProvisionCount && provisionDefault !== state.settings.defaultProvisionCount) {
    provisionDefault = state.settings.defaultProvisionCount;
    count.value = provisionDefault;
  }
  updateProvisionButton();
  for (const form of [timingForm, $("policy"), $("rollout-policy"), $("advance-date")]) {
    updateActionControl(form.querySelector("button"));
  }
  $("import").disabled = !state.ready;
  fillChannelOptions($("provision").elements.channel);
  fillChannelOptions($("release-channel"));
  fillChannelOptions($("policy-channel"));
  if (currentTab === "fleet") drawFleet();
  if (currentTab === "gitops") {
    loadRolloutPolicy();
    loadPolicy();
  }
  if ($("details").open) drawDetails();
}

function clusterStatusVariant(status) {
  if (status === "Stable") return "good";
  if (["Stuck", "Unhealthy", "Soak interrupted"].includes(status)) return "bad";
  if (["Queued", "Upgrading", "Soaking", "Installing"].includes(status)) return "warn";
  return "";
}

function displayCatalogTime(timestamp) {
  return new Date(timestamp).toISOString().slice(0, 16).replace("T", " ") + " UTC";
}

function dayOffsetStatus(listedSince) {
  if (!state.dayOffset) return {label: "Off"};
  if (!listedSince || !state.catalogNow) return {label: "Awaiting catalog"};
  const clearsAt = Date.parse(listedSince) + state.dayOffset * millisecondsPerDay;
  const daysLeft = Math.ceil((clearsAt - Date.parse(state.catalogNow)) / millisecondsPerDay);
  if (daysLeft <= 0) return {label: "Cleared", variant: "good"};
  return {
    label: daysLeft + (daysLeft === 1 ? " day left" : " days left"),
    variant: "warn",
    clearsAt: displayCatalogTime(clearsAt),
  };
}

function drawFleet() {
  const filter = $("cluster-filter").value.toLowerCase();
  const waiting = new Map();
  for (const channel of state.channels) {
    if (channel.latestVersion && channel.latestVersion !== channel.default?.version) {
      const delay = dayOffsetStatus(channel.latestListedSince);
      if (delay.clearsAt) waiting.set(channel.name, delay);
    }
  }
  const signature = JSON.stringify([state.channels, [...waiting], filter, state.clusters.map(row => [
    row.name, row.channel, row.version, row.desired, row.status, row.hasSlot, row.armed
  ])]);
  if (signature === fleetSignature) return;
  fleetSignature = signature;
  const byChannel = new Map(state.channels.map(row => [row.name, new Map()]));
  for (const cluster of state.clusters) {
    if (!byChannel.has(cluster.channel)) byChannel.set(cluster.channel, new Map());
    const counts = byChannel.get(cluster.channel);
    const key = cluster.version || "Installing";
    counts.set(key, (counts.get(key) || 0) + 1);
  }
  const distribution = document.createDocumentFragment();
  for (const [channel, versions] of byChannel.entries()) {
    const tr = el("tr");
    cell(tr, channel);
    const config = channelRow(channel);
    const latest = cell(tr, config?.latestVersion ? badge(config.latestVersion) : "—");
    const delay = waiting.get(channel);
    if (delay) {
      latest.append(el("small", "Day-offset · " + delay.label, "release-detail"));
      latest.title = "Clears day-offset " + delay.clearsAt;
    }
    cell(tr, config?.default?.version ? badge(config.default.version, config.selectable ? "good" : "warn") : "—");
    const running = cell(tr, "");
    if (!versions.size) running.append(el("span", "—", "quiet"));
    for (const [version, count] of [...versions].sort(([a],[b]) => versionOrder.compare(b,a))) {
      const pair = el("span", "", "version-count");
      pair.append(badge(version, version === config?.default?.version ? "good" : ""), el("b", "×" + count));
      running.append(pair);
    }
    cell(tr, String([...versions.values()].reduce((sum, n) => sum + n, 0)), "right mono");
    distribution.append(tr);
  }
  $("distribution").replaceChildren(distribution);
  const matches = state.clusters.filter(row => [row.name, row.channel, row.version, row.status].some(term => term.toLowerCase().includes(filter)));
  $("cluster-table").hidden = !matches.length;
  $("cluster-empty").hidden = !!matches.length;
  $("cluster-empty").textContent = state.clusters.length ? "No clusters match this filter." : "Provision clusters to start a rollout.";
  const clusterRows = document.createDocumentFragment();
  for (const row of matches) {
    const tr = el("tr");
    cell(tr, button(row.name, "link-button mono", () => openCluster(row.name)));
    cell(tr, row.channel);
    cell(tr, row.version || "—", "mono");
    cell(tr, row.desired || "—", "mono");
    const status = cell(tr, badge(row.status, clusterStatusVariant(row.status)));
    if (row.armed) status.append(document.createTextNode(" "), badge("Fault armed", "warn"));
    cell(tr, row.hasSlot ? badge("Held", "good") : "—");
    clusterRows.append(tr);
  }
  $("cluster-rows").replaceChildren(clusterRows);
}

function showTab(tab) {
  currentTab = tab;
  for (const item of document.querySelectorAll("[data-tab]")) {
    const active = item.dataset.tab === tab;
    item.setAttribute("aria-selected", String(active));
    $(item.dataset.tab).hidden = !active;
  }
  if (tab === "fleet") drawFleet();
  if (tab === "cincinnati") loadReleases();
  if (tab === "gitops") {
    loadRolloutPolicy();
    loadPolicy();
  }
  if (tab === "observability") loadMonitoring();
}

async function loadReleases() {
  const channel = $("release-channel").value;
  if (!channel) return;
  const id = ++releaseRequest;
  try {
    const next = await request("/lab/releases/" + encodeURIComponent(channel));
    if (id !== releaseRequest) return;
    releases = next;
    const mode = channelRow(channel)?.mode || "online";
    const channelChanged = loadedReleaseChannel !== channel;
    if (channelChanged || loadedSourceMode !== mode) {
      $("source-mode").elements.mode.value = mode;
      loadedSourceMode = mode;
    }
    loadedReleaseChannel = channel;
    fillReleaseTargets(channel);
    suggestReleaseVersion(channel, channelChanged);
    drawReleases();
  } catch (error) { notify(error.message, true); }
}

function fillReleaseTargets(channel) {
  const field = $("release-targets");
  const choices = channelRow(channel)?.releaseChannels || [channel];
  const signature = choices.join(",");
  if (field.dataset.options === signature) return;
  field.dataset.options = signature;
  field.replaceChildren(...choices.map(name => {
    const label = el("label");
    const input = el("input");
    input.type = "checkbox";
    input.name = "channels";
    input.value = name;
    input.defaultChecked = true;
    label.append(input, document.createTextNode(name));
    return label;
  }));
}

function selectedReleaseTargets() {
  return [...$("release-targets").querySelectorAll("input:checked")].map(input => input.value);
}

function suggestReleaseVersion(channel, channelChanged = false) {
  if (loadedReleaseChannel !== channel) return;
  const targets = selectedReleaseTargets();
  const form = $("new-release");
  updateActionControl(form.querySelector("button"));
  if (!targets.length) return;
  const stablePatch = /^\d+\.\d+\.(\d+)(?:\+[\w.-]+)?$/;
  const ownLatest = releases.find(row => stablePatch.test(row.version))?.version;
  const patches = targets.map(target => {
    const latest = target === channel ? ownLatest : channelRow(target)?.latestVersion;
    return Number(stablePatch.exec(latest || "")?.[1] ?? -1);
  });
  const minor = channel.slice(channel.lastIndexOf("-") + 1);
  const next = minor + "." + (Math.max(-1, ...patches) + 1);
  const input = form.elements.version;
  if ((channelChanged || !input.value || input.value === input.placeholder) && input.value !== next) input.value = next;
  input.placeholder = next;
}

async function performRelease(channel, data, control) {
  if (await perform({...data, channel}, control)) {
    await loadReleases();
    setTimeout(() => { if (currentTab === "cincinnati") loadReleases(); }, 1400);
    return true;
  }
  return false;
}

function drawReleases() {
  const channel = $("release-channel").value;
  if (channel !== loadedReleaseChannel) return;
  const filter = $("release-filter").value.toLowerCase();
  const published = channelRow(channel);
  const matching = releases.filter(row => row.version.includes(filter) || row.image.toLowerCase().includes(filter));
  const delays = matching.map(release => {
    if (published?.mode && published.mode !== "online") return {label: "—"};
    return dayOffsetStatus(release.listedSince);
  });
  const defaultRelease = published?.default;
  const minimum = state.policies[channel]?.minVersion;
  const signature = JSON.stringify([channel, matching, delays, defaultRelease, minimum]);
  if (signature === releaseSignature) return;
  releaseSignature = signature;
  const rows = document.createDocumentFragment();
  for (const [index, release] of matching.entries()) {
    const tr = el("tr");
    const version = el("span", release.version, "mono");
    version.title = release.image;
    const releaseCell = cell(tr, version);
    const selected = release.version === defaultRelease?.version && release.image === defaultRelease?.image;
    if (selected) releaseCell.append(el("small", "Default Z", "release-detail"));
    const delay = delays[index];
    const bypassed = selected && minimum === release.version && delay.clearsAt;
    const dayOffset = cell(tr, badge(bypassed ? "Hotfix floor" : delay.label, bypassed ? "good" : delay.variant));
    const listed = release.listedSince && displayCatalogTime(release.listedSince);
    if (delay.clearsAt) {
      dayOffset.append(el("small", (bypassed ? "Ordinary delay ends " : "Clears ") + delay.clearsAt, "release-detail"));
      dayOffset.title = "Listed since " + listed;
    } else if (listed && delay.label !== "—") {
      dayOffset.append(el("small", "Listed " + listed, "release-detail"));
    }
    const exclusion = release.excluded ? "Locally excluded" : release.blocked ? "Blocked by graph" : "Clear";
    cell(tr, badge(exclusion, exclusion === "Clear" ? "" : "bad"));
    const ci = el("select");
    ci.setAttribute("aria-label", "CI result for " + release.version);
    for (const [status, label] of [["passed", "Passed"], ["failed", "Failed"], ["pending", "Pending"], ["none", "No result"]]) ci.add(new Option(label, status));
    ci.value = release.ci;
    ci.addEventListener("change", async () => {
      if (!await performRelease(channel, {kind: "release", version: release.version, ci: ci.value}, ci)) ci.value = release.ci;
    });
    const proof = cell(tr, ci);
    if (release.ci === "pending" && release.evidence !== "none") {
      proof.append(el("small", " Last result: " + release.evidence));
    }
    const actions = cell(tr, "", "right");
    const exclude = button(release.excluded ? "Unexclude" : "Exclude", "button ghost small",
      () => performRelease(channel, {kind: "release", version: release.version, excluded: !release.excluded}, exclude));
    exclude.setAttribute("aria-label", (release.excluded ? "Unexclude " : "Exclude ") + release.version);
    actions.append(exclude);
    rows.append(tr);
  }
  $("release-rows").replaceChildren(rows);
}

function loadRolloutPolicy() {
  if (!state.ready || !state.zOffsets) return;
  const rollout = {...state.zOffsets, dayOffset: state.dayOffset};
  const signature = JSON.stringify(rollout);
  if (signature === rolloutSignature) return;
  rolloutSignature = signature;
  const form = $("rollout-policy").elements;
  for (const [name, value] of Object.entries(rollout)) form[name].value = value;
}

function loadPolicy() {
  const channel = $("policy-channel").value;
  const policy = state.policies[channel];
  if (!policy) return;
  drawPublication();
  const signature = JSON.stringify([channel, policy]);
  if (signature === policySignature) return;
  if (policyDirty) notify("The channel policy changed. The form now shows the latest settings.");
  policyDirty = false;
  policySignature = signature;
  const form = $("policy").elements;
  form.allowed.checked = policy.allowed;
  form.closed.checked = policy.installsClosed;
  form.minVersion.value = policy.minVersion;
  form.featureGates.value = policy.featureGates?.join(", ") || "";
  form.acks.value = policy.acknowledgements?.join(", ") || "";
}

function drawPublication() {
  const channel = channelRow($("policy-channel").value);
  if (!channel) return;
  $("pub-channel").textContent = channel.name;
  $("pub-default").textContent = channel.default?.version || "—";
  $("pub-previous").textContent = channel.previous || "—";
  const tier = channel.name.slice(0, channel.name.lastIndexOf("-"));
  $("pub-offset").textContent = state.zOffsets?.[tier] ?? "—";
  $("pub-reason").textContent = channel.reason || "Unpublished";
}

async function loadMonitoring() {
  const id = ++monitoringRequest;
  const run = state.runId;
  try {
    const snapshot = await request("/lab/monitoring");
    if (id !== monitoringRequest || run !== state.runId || currentTab !== "observability") return;
    $("prometheus-link").href = snapshot.prometheusUrl;
    $("prometheus-link").hidden = !snapshot.prometheusUrl;
    showMonitoringError("alert-error", snapshot.alertError);
    showMonitoringError("metric-error", snapshot.metricsError);
    drawAlerts(snapshot.alerts || []);
    if (!snapshot.metricsError) metrics = snapshot.metrics || [];
    drawMetrics();
  } catch (error) {
    if (id === monitoringRequest && run === state.runId && currentTab === "observability") showMonitoringError("alert-error", error.message);
  }
}

function showMonitoringError(id, message) {
  $(id).textContent = message || "";
  $(id).hidden = !message;
}

function drawAlerts(alerts) {
  const rank = {firing: 0, pending: 1, resolved: 2};
  const clusterNames = new Map(state.clusters.map(row => [row.uid, row.name]));
  alerts.sort((a, b) => rank[a.state] - rank[b.state] || (b.resolvedAt || b.activeAt).localeCompare(a.resolvedAt || a.activeAt) || a.labels.alertname.localeCompare(b.labels.alertname));
  const signature = JSON.stringify([alerts, [...clusterNames]]);
  if (signature === alertSignature) return;
  alertSignature = signature;
  $("alert-table").hidden = !alerts.length;
  $("alert-empty").hidden = !!alerts.length;
  $("alert-empty").textContent = "No alerts in this run.";
  const rows = document.createDocumentFragment();
  for (const alert of alerts) {
    const tr = el("tr");
    const {alertname, channel, version, uuid} = alert.labels;
    const title = cell(tr, alertname);
    title.title = alert.annotations?.description || "";
    title.append(el("small", alert.annotations?.summary || "", "alert-summary"));
    const status = alert.state[0].toUpperCase() + alert.state.slice(1);
    cell(tr, badge(status, alert.state === "firing" ? "bad" : alert.state === "pending" ? "warn" : "good"));
    const scope = el("div", "", "alert-scope");
    const name = clusterNames.get(uuid);
    if (name) scope.append(button(name, "link-button mono", () => openCluster(name)));
    else if (uuid) scope.append(el("span", uuid, "mono"));
    if (channel) scope.append(el("span", channel));
    if (version) scope.append(el("span", version, "mono"));
    cell(tr, scope.childElementCount ? scope : "—");
    cell(tr, displayTime(alert.activeAt), "mono");
    cell(tr, displayTime(alert.resolvedAt), "mono");
    rows.append(tr);
  }
  $("alert-rows").replaceChildren(rows);
}

function drawMetrics() {
  const filter = $("metric-filter").value.trim().toLowerCase();
  const rows = metrics.map(sample => {
    const {__name__: name, job, instance, ...labels} = sample.metric;
    const scope = Object.entries(labels).sort().map(([key, value]) => key + "=" + JSON.stringify(value)).join(", ");
    return [name, scope, sample.value[1]];
  }).filter(([name, scope]) => (name + " " + scope).toLowerCase().includes(filter));
  rows.sort(([first, a], [second, b]) => first.localeCompare(second) || a.localeCompare(b));
  const signature = JSON.stringify([rows, filter, metrics.length]);
  if (signature === metricSignature) return;
  metricSignature = signature;
  $("metric-table").hidden = !rows.length;
  $("metric-empty").hidden = !!rows.length;
  $("metric-empty").textContent = metrics.length ? "No metrics match this filter." : "Waiting for the first scrape…";
  $("metric-rows").replaceChildren(...rows.map(([name, scope, value]) => {
    const tr = el("tr");
    cell(tr, name, "mono");
    cell(tr, scope || "—", "mono");
    cell(tr, value, "right mono");
    return tr;
  }));
}

function openCluster(name) {
  selectedCluster = name;
  const row = state.clusters.find(item => item.name === name);
  if (!row) return;
  clusterBaseline = undefined;
  syncClusterControls(row);
  $("arm-failure").elements.failure.value = row.armed || "";
  detailSignature = "";
  $("timeline").replaceChildren();
  $("details").showModal();
  drawDetails();
}

function syncClusterControls(row) {
  const form = $("cluster-controls").elements;
  const previous = clusterBaseline;
  const channelEdited = previous && (form.channel.value !== previous.channel || form.acks.value.trim());
  const pinEdited = previous && form.pin.value.trim() !== previous.pin;
  const disableEdited = previous && form.disabled.checked !== previous.disabled;
  // Leave local edits alone unless another tab changed the very same field.
  if (!previous || row.channel !== previous.channel) {
    if (channelEdited && form.channel.value !== row.channel) notify("Channel changed elsewhere. Review the new channel before saving.", true);
    fillChannelOptions(form.channel, row.channel);
    form.channel.value = row.channel;
    form.acks.value = "";
  }
  if (!previous || row.pin !== previous.pin) {
    if (pinEdited && form.pin.value.trim() !== row.pin) notify("Pin changed elsewhere. Review the new pin before saving.", true);
    form.pin.value = row.pin;
  }
  if (!disableEdited || row.disabled !== previous.disabled) form.disabled.checked = row.disabled;
  clusterBaseline = {uid: row.uid, channel: row.channel, pin: row.pin, disabled: row.disabled};
}

async function drawDetails() {
  const row = state.clusters.find(item => item.name === selectedCluster);
  if (!row || row.uid !== clusterBaseline.uid) {
    $("details").close();
    return;
  }
  const signature = JSON.stringify(row);
  if (signature === detailSignature) return;
  detailSignature = signature;
  syncClusterControls(row);
  $("detail-name").textContent = row.name;
  $("detail-status").replaceChildren(badge(row.status, clusterStatusVariant(row.status)));
  $("detail-running").textContent = row.version || "—";
  $("detail-image").textContent = row.image || "—";
  $("detail-fault").textContent = row.faultTriggered ? row.fault : row.fault ? "Scheduled · " + row.fault : row.armed ? "Armed · " + row.armed : "—";
  updateActionControl($("recover"));
  $("conditions").replaceChildren(...(row.conditions || []).map(condition => {
    const element = el("div", "", "condition");
    element.append(badge(condition.type, condition.status === "True" ? "good" : ""), el("small", condition.message || condition.reason));
    return element;
  }));
  try {
    const timeline = await request("/lab/timeline/" + encodeURIComponent(row.name));
    if (selectedCluster !== row.name || !$("details").open || signature !== detailSignature) return;
    $("timeline").replaceChildren(...(timeline || []).slice().reverse().map(event => {
      const item = el("li");
      item.append(el("time", displayTime(event.at)), document.createTextNode(event.message));
      return item;
    }));
  } catch (error) {
    if (selectedCluster !== row.name || !$("details").open || signature !== detailSignature) return;
    detailSignature = "";
    notify(error.message, true);
  }
}

const timingForm = $("timing-form");
const clockChange = mode => request("/lab/clock", {mode}).then(refreshState).catch(error => notify(error.message, true));

document.querySelectorAll("[data-tab]").forEach(item => item.addEventListener("click", () => showTab(item.dataset.tab)));
$("cluster-filter").addEventListener("input", drawFleet);
$("release-channel").addEventListener("change", loadReleases);
$("release-filter").addEventListener("input", drawReleases);
$("release-targets").addEventListener("change", () => suggestReleaseVersion($("release-channel").value));
$("policy-channel").addEventListener("change", () => {
  policyDirty = false;
  loadPolicy();
});
$("policy").addEventListener("input", () => { policyDirty = true; });
$("metric-filter").addEventListener("input", drawMetrics);
$("clock-toggle").addEventListener("click", () => clockChange(state.paused ? "run" : "pause"));
$("clock-step").addEventListener("click", () => clockChange("step"));
$("detail-close").addEventListener("click", () => $("details").close());
$("timing-open").addEventListener("click", () => {
  for (const [key, value] of Object.entries(state.settings)) timingForm.elements[key].value = value;
  $("timing").showModal();
});
$("timing-close").addEventListener("click", () => $("timing").close());
$("reset-open").addEventListener("click", () => {
  $("reset-export").hidden = !state.actionCount;
  $("reset-run").showModal();
});
$("reset-cancel").addEventListener("click", () => $("reset-run").close());
$("reset-run").addEventListener("cancel", event => { if (resetting) event.preventDefault(); });
$("reset-confirm").addEventListener("click", async event => {
  const button = event.currentTarget;
  resetting = true;
  button.disabled = true;
  button.textContent = "Resetting…";
  $("reset-cancel").disabled = true;
  try {
    await request("/lab/reset", {confirmed: true});
    window.location.reload();
  } catch (error) {
    $("reset-run").close();
    notify(error.message, true);
    resetting = false;
    button.disabled = false;
    button.textContent = "Reset run";
    $("reset-cancel").disabled = false;
  }
});
$("import").addEventListener("click", () => $("scenario-file").click());
$("scenario-file").addEventListener("change", async event => {
  const file = event.target.files[0];
  if (!file) return;
  try {
    const result = await request("/lab/scenario", JSON.parse(await file.text()));
    notify(result.message);
    await refreshState();
  } catch (error) { notify(error.message, true); }
  event.target.value = "";
});

$("provision").addEventListener("submit", async event => {
  event.preventDefault();
  if (provisioning || !state.ready || state.replaying > 0) return;
  const form = event.target.elements;
  provisioning = true;
  updateProvisionButton();
  try {
    await perform({kind: "provision", channel: form.channel.value, count: Number(form.count.value)});
  } finally {
    provisioning = false;
    updateProvisionButton();
  }
});
$("source-mode").addEventListener("submit", event => {
  event.preventDefault();
  performRelease($("release-channel").value, {kind: "channel-source", mode: event.target.elements.mode.value}, event.submitter);
});
$("new-release").addEventListener("submit", async event => {
  event.preventDefault();
  const channel = $("release-channel").value;
  const channels = selectedReleaseTargets();
  if (!channel || loadedReleaseChannel !== channel || publishingRelease || !channels.length) return;
  const form = event.target.elements;
  const version = form.version.value.trim() || form.version.placeholder;
  publishingRelease = true;
  try {
    if (await performRelease(channel, {kind: "add-release", channels, version, image: form.image.value.trim(), ci: form.ci.value}, event.submitter) && $("release-channel").value === channel) {
      event.target.reset();
    }
  } finally {
    publishingRelease = false;
    suggestReleaseVersion($("release-channel").value);
  }
});
$("policy").addEventListener("submit", event => {
  event.preventDefault();
  const form = event.target.elements;
  policyDirty = false;
  perform({kind: "gitops", channel: $("policy-channel").value, policy: {
    allowed: form.allowed.checked, installsClosed: form.closed.checked,
    minVersion: form.minVersion.value.trim(), featureGates: csv(form.featureGates.value), acknowledgements: csv(form.acks.value),
  }}, event.submitter);
});
$("rollout-policy").addEventListener("submit", event => {
  event.preventDefault();
  const form = event.target.elements;
  perform({kind: "gitops", dayOffset: Number(form.dayOffset.value), zOffsets: {
    stable: Number(form.stable.value), eus: Number(form.eus.value), fast: Number(form.fast.value),
  }}, event.submitter);
});
$("advance-date").addEventListener("submit", event => {
  event.preventDefault();
  perform({kind: "advance-date", days: Number(event.target.elements.days.value)}, event.submitter);
});
timingForm.addEventListener("submit", async event => {
  event.preventDefault();
  const settings = Object.fromEntries([...new FormData(timingForm)].map(([key, value]) => [key, Number(value)]));
  if (await perform({kind: "settings", settings}, event.submitter)) $("timing").close();
});
$("cluster-controls").addEventListener("submit", async event => {
  event.preventDefault();
  const form = event.target.elements;
  const original = clusterBaseline;
  const data = {kind: "cluster", name: selectedCluster};
  if (form.pin.value.trim() !== original.pin) data.pin = form.pin.value.trim();
  if (form.disabled.checked !== original.disabled) data.disable = form.disabled.checked;
  if (form.channel.value !== original.channel || form.acks.value.trim()) {
    data.channel = form.channel.value;
    data.acknowledgements = csv(form.acks.value);
  }
  if (data.pin === undefined && data.disable === undefined && !data.channel) {
    notify("No changes to save.");
    return;
  }
  const acks = form.acks.value;
  if (await perform(data, event.submitter) && original.uid === clusterBaseline?.uid && form.acks.value === acks) form.acks.value = "";
});
$("arm-failure").addEventListener("submit", event => {
  event.preventDefault();
  perform({kind: "arm", name: selectedCluster, failure: event.target.elements.failure.value}, event.submitter);
});
$("recover").addEventListener("click", () => perform({kind: "recover", name: selectedCluster}, $("recover")));
$("delete-cluster").addEventListener("click", async () => {
  if (confirm("Delete " + selectedCluster + " from this lab?") && await perform({kind: "delete", name: selectedCluster}, $("delete-cluster"))) $("details").close();
});

async function poll() {
  try {
    await refreshState();
    if (currentTab === "cincinnati" && state.ready) await loadReleases();
    if (currentTab === "observability") await loadMonitoring();
  } catch {
    $("banner").textContent = "Waiting for the local lab to respond…";
    $("banner").hidden = false;
  }
  setTimeout(poll, 1100);
}
poll();
