import {patchChanges, differences} from "./changes.js";
import {clusterGroups, poolGroups, settings, validateRegistries} from "./fields.js";
import {checkPoolParent, claim, clusterDeletionBlock, resourcePath, segment, validIAMPath} from "./resources.js";
import {phaseOf} from "./ui.js";
import {suggestAWS} from "./aws.js";
import {prepare} from "./guided.js";
import {configurations, newDraft, prepared, resources, verifySaved} from "./configurations.js";
// Follow test/e2e-lifecycle/infra_test.go for both suggestions and generated ARNs.
import roleSuffixes from "./roles.json" with {type: "json"};

export function availableIssuer(config) {
  const {metadata, spec, status} = config;
  if (!metadata?.uid || metadata.deletionTimestamp || claim(config) || status?.phase === "Error") return false;
  return spec?.type === "managed" || (spec?.type === "unmanaged" && status?.phase === "Ready");
}

export function buildBody(path, fields, target, cluster) {
  const {name, aws, subnet} = fields;
  if (path === "dns_reservations") return {metadata:{name}, spec:{}};
  if (path === "oidc_configs") {
    const {mode, issuerUrl, secretArn, installerRoleArn} = fields;
    const spec = mode === "managed" ? {type: mode} : {type: mode, issuerUrl, secretArn, installerRoleArn};
    return {metadata: {name}, spec};
  }
  if (path === "nodepools") {
    const nodePool = scaling(fields);
    if (aws) {
      const {instanceType, instanceProfile} = fields;
      nodePool.platform = {type: "AWS", aws: {instanceType, instanceProfile, subnet: {id: subnet}}};
      const image = cluster.spec?.hostedCluster?.release?.image;
      if (image) nodePool.release = {image};
    }
    return {metadata: {name: cluster.metadata.name + "." + name}, spec: {nodePool}};
  }
  const {vpc, zone, prefix} = fields;
  const rolesRef = {};
  if (prefix?.trim()) {
    for (const [field, suffix] of Object.entries(roleSuffixes)) {
      rolesRef[field] = "arn:aws:iam::" + target.account + ":role/" + prefix + "-" + suffix;
    }
  }
  const platform = {type: "AWS", aws: {
    region: target.region, cloudProviderConfig: {vpc, zone, subnet: {id: subnet}}, rolesRef
  }};
  const spec = {channel: fields.channel, oidcConfigId: fields.oidc, hostedCluster: {networking: {}, platform}};
  if (fields.dns) spec.dnsReservationId = fields.dns;
  return {metadata: {name}, spec};
}

// Keep in sync with the operator's internal/render/nodepool.go fallback.
const defaultReplicas = 2;

export function scaling(fields, old) {
  const auto = fields.scaling === "auto";
  const values = auto ? {autoScaling: {min: Number(fields.min), max: Number(fields.max)}} :
    {replicas: Number(fields.replicas)};
  if (old) {
    if (auto && old.replicas != null) values.replicas = null;
    if (!auto && old.autoScaling != null) values.autoScaling = null;
    if (old.replicas == null && !old.autoScaling && !auto && values.replicas === defaultReplicas) return {};
    if (!differences(old, values, {partial: true}).length) return {};
  }
  return values;
}

export function validatePool(spec, existing = {}) {
  const pool = spec.nodePool || {};
  const {replicas, autoScaling} = {...existing.nodePool, ...pool};
  const valid = n => Number.isInteger(n) && n >= 0 && n <= 2147483647;
  if (replicas != null && !valid(replicas)) throw new Error("Replicas must be a non-negative integer.");
  if (autoScaling != null) {
    if (replicas != null) throw new Error("Choose either autoscaling or fixed replicas. Clear the other mode with null.");
    const {min, max} = {...existing.nodePool?.autoScaling, ...autoScaling};
    if (!valid(min) || !valid(max) || max < 1 || min > max) throw new Error("Use 0 ≤ minimum ≤ maximum and a maximum of at least 1.");
  }
  const aws = pool?.platform?.aws;
  if (aws?.rootVolume && (!valid(aws.rootVolume.size) || aws.rootVolume.size < 8)) throw new Error("Use at least 8 GiB for the root volume.");
  if (aws?.placement) {
    const saved = existing.nodePool?.platform?.aws?.placement;
    const placement = {...saved, ...aws.placement};
    // MergeSpecJSON preserves omitted members and clears pointers on null.
    if (aws.placement.capacityReservation) {
      placement.capacityReservation = {...saved?.capacityReservation, ...aws.placement.capacityReservation};
    }
    const {marketType, tenancy, capacityReservation} = placement;
    // SpotOptions is a value struct. Null leaves its saved price in place.
    const price = aws.placement.spot?.maxPrice ?? saved?.spot?.maxPrice;
    if (price && marketType !== "Spot") throw new Error("Remove Spot options before leaving Spot placement.");
    if (price === "" && !saved?.spot?.maxPrice) throw new Error("Provide a Spot price or omit Spot options.");
    if (capacityReservation?.id && ["Open","None"].includes(capacityReservation.preference)) {
      throw new Error("A reservation ID is incompatible with Open or None.");
    }
    if (marketType === "Spot" && (capacityReservation || (tenancy && tenancy !== "default"))) {
      throw new Error("Spot requires default tenancy and no capacity reservation.");
    }
    if (marketType === "CapacityBlocks" && !capacityReservation?.id) throw new Error("Capacity blocks require a reservation ID.");
    if (capacityReservation && tenancy === "host") throw new Error("Host tenancy cannot use a capacity reservation.");
  }
  const {maxUnavailable, maxSurge} = {...existing, ...spec};
  const zero = v => v === 0 || v === "0%";
  if (zero(maxUnavailable ?? 0) && zero(maxSurge ?? 1)) {
    throw new Error("maxUnavailable and maxSurge cannot both be 0. An upgrade would never make progress. maxUnavailable defaults to 0 when omitted.");
  }
  if (replicas != null && typeof maxUnavailable === "number" && maxUnavailable > replicas) throw new Error("Max unavailable exceeds replicas.");
}

function validateRoles(roles, partial = false) {
  if (!roles || typeof roles !== "object" || Array.isArray(roles)) throw new Error("Provide a rolesRef object.");
  for (const key of Object.keys(roles)) {
    if (!Object.hasOwn(roleSuffixes, key)) throw new Error("Unknown role field rolesRef." + key + ".");
  }
  for (const field of Object.keys(roleSuffixes)) {
    if (partial && !Object.hasOwn(roles, field)) continue;
    const arn = roles[field];
    const match = typeof arn === "string" && /^arn:[a-z0-9-]+:iam::\d{12}:role(\/(?:.*\/)?)[A-Za-z0-9_+=,.@-]{1,64}$/.exec(arn);
    if (!match || !validIAMPath(match[1])) {
      throw new Error("Provide a role ARN for rolesRef." + field + ".");
    }
  }
}

function validateClusterInputs(spec) {
  const platform = spec.hostedCluster?.platform;
  const aws = platform?.aws;
  if (platform?.type !== "AWS" || !aws) throw new Error("Provide an AWS platform with spec.hostedCluster.platform.aws.");
  const required = (value, field) => {
    if (typeof value !== "string" || !value.trim()) throw new Error("Provide " + field + ".");
  };
  required(aws.region, "spec.hostedCluster.platform.aws.region");
  const network = aws.cloudProviderConfig;
  required(network?.vpc, "a VPC ID in cloudProviderConfig.vpc");
  required(network?.zone, "an availability zone in cloudProviderConfig.zone");
  required(network?.subnet?.id, "a subnet ID in cloudProviderConfig.subnet.id");
  validateRoles(aws.rolesRef);
  required(spec.oidcConfigId, "an OIDC config UID in spec.oidcConfigId");
}

const automaticDNSNameLimit = 18;

// Validate the draft without rewriting pasted JSON. The API validates the full spec.
export function validateBody(path, text, cluster) {
  const body = JSON.parse(text);
  const name = body?.metadata?.name;
  const spec = body?.spec;
  if (typeof name !== "string" || !name.trim() || !spec || typeof spec !== "object" || Array.isArray(spec)) {
    throw new Error("Provide metadata.name and a spec object.");
  }
  if (body.status || body.metadata.uid || body.metadata.resourceVersion) {
    throw new Error("Remove status, metadata.uid and metadata.resourceVersion from the create request.");
  }
  const label = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;
  if (spec.nodePool?.platform?.aws && !spec.nodePool.platform.aws.instanceType) {
    throw new Error("Include existing AWS resources to supply worker instance settings.");
  }
  if (path === "clusters") {
    validateRegistries(spec);
    if (spec.pinVersion && spec.hostedCluster?.release?.image) throw new Error("Choose either a version pin or an install image.");
    const {networking, capabilities} = spec.hostedCluster || {};
    if (networking?.allocateNodeCIDRs === "Enabled" && networking.networkType !== "Other") {
      throw new Error("Node CIDR allocation requires network type Other.");
    }
    const {enabled = [], disabled = []} = capabilities || {};
    if (enabled.some(c => disabled.includes(c))) throw new Error("A capability cannot be both enabled and disabled.");
    if (disabled.includes("Ingress") && !disabled.includes("Console")) throw new Error("Disable Console when disabling Ingress.");
    if (!label.test(name)) throw new Error("Use a DNS label for the cluster name.");
    if (name.length > automaticDNSNameLimit && (typeof spec.dnsReservationId !== "string" || !spec.dnsReservationId.trim())) {
      throw new Error("Names longer than " + automaticDNSNameLimit + " characters require a DNS reservation.");
    }
    if (typeof spec.channel !== "string" || !spec.channel.trim()) throw new Error("Choose a release channel.");
    validateClusterInputs(spec);
  }
  if (path === "nodepools") {
    const prefix = cluster.metadata.name + ".";
    if (!name.startsWith(prefix) || !label.test(name.slice(prefix.length))) {
      throw new Error("Use " + prefix + " followed by a single DNS label for the node pool name.");
    }
    const pool = spec.nodePool;
    if (!pool || typeof pool !== "object" || Array.isArray(pool) || (pool.clusterName && pool.clusterName !== cluster.metadata.name)) {
      throw new Error("Provide spec.nodePool for " + cluster.metadata.name + ".");
    }
    validatePool(spec);
  }
  if (path === "dns_reservations" && (name.length > 253 || !name.split(".").every(part => label.test(part)))) {
    throw new Error("Use a DNS subdomain for the reservation name.");
  }
  if (path === "oidc_configs" && !["managed", "unmanaged"].includes(spec.type)) {
    throw new Error("Set spec.type to managed or unmanaged.");
  }
  return name;
}

// Restrict top-level fields in pasted patches. Nested tag and property keys are customer-defined.
const patchFields = groups => new Set(Object.values(groups).flat().map(([path]) => path.split(".")[0]));
const clusterFields = patchFields(clusterGroups).add("controlPlaneUpgradePolicy");
const poolFields = patchFields(poolGroups);

export function checkEdit(spec, path) {
  const hc = spec.hostedCluster;
  if (hc?.platform?.aws?.rolesRef !== undefined) validateRoles(hc.platform.aws.rolesRef, true);
  const pool = spec.nodePool;
  const immutable = [spec.dnsReservationId, spec.oidcConfigId, spec.properties?.zero_egress,
    hc?.networking, hc?.dns, hc?.capabilities, hc?.etcd, hc?.platform?.type, hc?.release,
    spec.ec2InstanceMetadataHttpTokens, pool?.platform?.type, pool?.platform?.aws?.imageType,
    pool?.platform?.aws?.rootVolume, pool?.clusterName];
  if (immutable.some(v => v !== undefined)) throw new Error("Remove install-only fields from the patch.");
  const allowed = path === "nodepools" ? poolFields : clusterFields;
  for (const key of Object.keys(spec)) {
    if (!allowed.has(key)) throw new Error("Unknown update field spec." + key + ".");
  }
  if (spec.additionalTrustBundle === "REDACTED") throw new Error("Omit the redacted trust bundle to preserve it.");
}

export function mirrorDraft(fields, existing) {
  const mirrors = fields.mirrors.split("\n").map(v => v.trim()).filter(Boolean);
  return existing ? {mirrors} : {id: fields.name, type: "digest", source: fields.source, mirrors};
}

export function reviewMirror(text, current) {
  const body = JSON.parse(text);
  if (!Array.isArray(body?.mirrors) || !body.mirrors.length || body.mirrors.some(m => typeof m !== "string" || !m.trim())) {
    throw new Error("Provide at least one mirror repository.");
  }
  if (!current) {
    if (!/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(body.id || "") || !body.source) throw new Error("Provide a valid mirror ID and source.");
    return {text, name: body.id};
  }
  if (Object.keys(body).some(k => k !== "mirrors")) throw new Error("Only the mirrors list can be changed.");
  const changes = differences({mirrors: current.mirrors}, body);
  if (!changes.length) throw new Error("Change the mirror list before reviewing.");
  return {text, changes, name: current.id};
}

// A name can be reused after deletion. Check the original UID immediately before writing.
export async function verifyIdentity(api, path, original) {
  const latest = await api(path);
  if (!original.metadata.uid || latest.metadata?.uid !== original.metadata.uid ||
      latest.metadata.name !== original.metadata.name || latest.metadata.deletionTimestamp) {
    throw new Error("The resource was replaced or is being deleted. Refresh before continuing.");
  }
  return latest;
}

export async function verifyClusterDeletion(api, path, original) {
  const latest = await verifyIdentity(api, path, original);
  const blocked = clusterDeletionBlock(latest);
  if (blocked) throw new Error(blocked);
  if (phaseOf(latest) !== phaseOf(original)) {
    throw new Error("The cluster phase changed. Refresh and review it again.");
  }
}

// Bind a prepared CloudFormation zone to the hosted cluster name. A DNS
// reservation can supply a different internal name from metadata.name.
export function checkBinding(config, name, dns, reservations) {
  if (!config.stack) return;
  const hosted = dns ? reservations.get(dns) : name;
  if (dns && !hosted) throw new Error("Choose a listed DNS reservation so the private zone can be verified.");
  if (hosted !== config.name) {
    throw new Error("The private zone for " + config.stack + " requires the internal name " + config.name +
      ". Check the cluster name and DNS reservation, or use a different network.");
  }
}

export function matchesInfrastructure(draft, spec, target) {
  const r = resources(draft);
  const aws = spec?.hostedCluster?.platform?.aws;
  const network = aws?.cloudProviderConfig;
  return spec?.oidcConfigId === r.oidcUID && aws?.region === target.region &&
    network?.vpc === r.vpc && network?.subnet?.id === r.subnet && network?.zone === draft.done[4].zone &&
    Object.entries(roleSuffixes).every(([key, suffix]) =>
      aws.rolesRef?.[key] === "arn:aws:iam::" + target.account + ":role/" + r.prefix + "-" + suffix);
}

function infrastructureForm(form, signal, choicesReady, generate) {
  const target = form.closest("dialog").dataset;
  const $ = selector => form.querySelector(selector);
  const choice = $("#infra-choice");
  const status = $("#infra-status");
  const start = $("#new-infra");
  const field = name => form.elements.namedItem(name);
  const value = name => field(name).value.trim();
  const reservations = () => new Map(Array.from($("#reservations").options, o => [o.value, o.dataset.internal]));
  let active, lookup;
  function refreshOptions() {
    choice.replaceChildren(new Option("Enter manually", ""));
    try {
      for (const draft of configurations().list()) {
        const note = draft.claimedBy ? " · In use" : prepared(draft) ? "" : " · Resume setup";
        choice.add(new Option(draft.values.name + note, draft.id));
      }
    } catch { status.textContent = "Browser storage unavailable. Enter the resources manually."; }
    choice.value = active?.id || "";
  }
  function stopLookup() {
    lookup?.abort();
    lookup = null;
    start.disabled = false;
  }
  async function apply(draft) {
    stopLookup();
    lookup = new AbortController();
    const pending = AbortSignal.any([signal, lookup.signal]);
    start.disabled = true;
    status.textContent = "Verifying the issuer, IAM roles and network…";
    try {
      const [result] = await Promise.all([verifySaved(draft, pending), choicesReady]);
      if (pending.aborted) return;
      if (!result.ready) throw new Error(result.message);
      const r = resources(draft);
      checkBinding(r, value("name") || r.name, value("dns"), reservations());
      const updates = {oidc:r.oidcUID, prefix:r.prefix, vpc:r.vpc, subnet:r.subnet, zone:result.zone};
      const replaces = Object.entries(updates).some(([k,v]) => value(k) && value(k) !== v);
      if (replaces && !confirm("Replace the current OIDC and AWS fields with “" + r.name + "”? Your other settings will be kept.")) {
        status.textContent = "Original fields kept.";
        return;
      }
      // A newly prepared issuer may be newer than the initial list request.
      if (![...field("oidc").options].some(o => o.value === r.oidcUID)) {
        field("oidc").add(new Option(r.oidc + " · managed", r.oidcUID));
      }
      $("#issuer-status").textContent = "";
      if (!value("name")) field("name").value = r.name;
      field("vpc").value = r.vpc;
      field("vpc").dispatchEvent(new Event("input"));
      for (const [k,v] of Object.entries(updates)) field(k).value = v;
      field("subnet").dispatchEvent(new Event("input"));
      active = draft;
      stopLookup();
      refreshOptions();
      generate();
    } catch (e) {
      if (!pending.aborted) status.textContent = e.message;
    } finally {
      if (!pending.aborted) {
        stopLookup();
        refreshOptions();
      }
    }
  }
  async function setup(draft) {
    stopLookup();
    choice.value = active?.id || "";
    const result = await prepare(draft, "Use in cluster form");
    if (signal.aborted) return;
    refreshOptions();
    if (result) await apply(result);
  }
  function select(id) {
    stopLookup();
    if (!id) {
      active = null;
      status.textContent = "Manual configuration. Existing fields kept.";
      return;
    }
    const draft = configurations().read(id);
    if (!draft) {
      status.textContent = "Configuration unavailable in this browser for this account and profile.";
      return;
    }
    choice.value = id;
    if (prepared(draft)) apply(draft);
    else setup(draft);
  }
  status.textContent = "";
  start.disabled = false;
  refreshOptions();
  choice.onchange = () => select(choice.value);
  start.onclick = () => {
    const proposed = value("dns") ? reservations().get(value("dns")) : value("name");
    setup(newDraft(proposed?.length <= 18 ? proposed : ""));
  };
  form.addEventListener("input", event => {
    if (event.target === choice) return;
    if (lookup) {
      stopLookup();
      choice.value = active?.id || "";
      status.textContent = "Form changed. Select the configuration again to apply it.";
    }
  }, {signal});
  return {
    select, stopLookup,
    describe(spec) {
      if (!active || lookup) return;
      const r = resources(active);
      status.textContent = !matchesInfrastructure(active, spec, target) ? "Customized fields. Check your resources before sending." :
        r.stack ? "Verified · Private zone " + r.name + ".hypershift.local" :
        "Verified · Check private DNS and egress for this network.";
    },
    async recheck(text) {
      if (!active) return;
      const {spec} = JSON.parse(text);
      if (!matchesInfrastructure(active, spec, target)) return;
      const result = await verifySaved(active, signal);
      if (!result.ready) throw new Error(result.message);
      if (!matchesInfrastructure(active, spec, target)) {
        throw new Error("Infrastructure changed. Review the configuration before creating a cluster.");
      }
    },
    review(text) {
      if (lookup) throw new Error("Wait for the infrastructure check to finish.");
      if (!active) return;
      const body = JSON.parse(text);
      const config = resources(active);
      if (body.spec?.hostedCluster?.platform?.aws?.cloudProviderConfig?.vpc === config.vpc)
        checkBinding(config, body.metadata?.name, body.spec.dnsReservationId, reservations());
      return !matchesInfrastructure(active, body.spec, target);
    }
  };
}

export function setupCreate({api, collection, copyButton, refresh, schedule, comparison}) {
  const dialog = document.querySelector("#create");
  const $ = selector => dialog.querySelector(selector);
  const form = $("#fields");
  const editor = $("#body");
  const error = $("#create-error");
  const send = $("#send");
  const success = document.querySelector("#created");
  const kinds = {clusters: "cluster", nodepools: "node pool", oidc_configs: "OIDC config", dns_reservations:"DNS reservation", image_mirrors: "image mirror"};
  let infrastructure, path, cluster, current, endpoint, method, readSettings, lookups, manual, original, reviewed, armTimer;

  function group(id, enabled) {
    const fieldset = $("#" + id);
    fieldset.hidden = fieldset.disabled = !enabled;
  }

  function generate() {
    group("fixed", form.elements.scaling.value === "fixed");
    group("auto", form.elements.scaling.value === "auto");
    group("network", path === "clusters" || form.elements.aws.checked);
    group("unmanaged", form.elements.mode.value === "unmanaged");
    const fields = Object.fromEntries(Array.from(new FormData(form), ([k, v]) => [k, v.trim()]));
    if (path === "clusters" && !current) {
      const dns = form.elements.dns;
      dns.required = fields.name.length > automaticDNSNameLimit;
      dns.placeholder = dns.required ? "Choose or enter a reservation UID" : "Automatic reservation";
    }
    try {
      if (path === "image_mirrors") {
        editor.value = JSON.stringify(method === "DELETE" ? current : mirrorDraft(fields, current), null, 2);
        error.hidden = true;
        return;
      }
      const draft = current ? {spec: {}} : buildBody(path, fields, dialog.dataset, cluster);
      if (current && path === "nodepools") {
        const changes = scaling(fields, current.spec.nodePool);
        if (Object.keys(changes).length) draft.spec.nodePool = changes;
      }
      readSettings(draft.spec);
      infrastructure?.describe(draft.spec);
      editor.value = JSON.stringify(draft, null, 2);
      error.hidden = true;
    } catch (e) {
      editor.value = "";
      error.textContent = e.message;
      error.hidden = false;
    }
  }

  function display() {
    clearTimeout(armTimer);
    const deleting = method === "DELETE";
    const action = deleting ? "Delete " : current ? "Edit " : "Create ";
    $("#create-title").textContent = reviewed ? "Review " + kinds[path] + " · " + reviewed.name :
      action + kinds[path] + (current ? " · " + (current.id || current.metadata.name) : "");
    $("#custom-infra").hidden = !reviewed?.custom;
    $("#patch-review").hidden = !reviewed?.changes;
    if (reviewed?.changes) $("#patch-review").replaceChildren(comparison(reviewed.changes, ["Current", "Patch"]));
    form.hidden = deleting || manual || !!reviewed;
    $(".draft-actions strong").textContent = deleting ? "Mirror to delete · no request body" : "Request JSON";
    editor.readOnly = !manual || !!reviewed;
    $("#edit-json").textContent = manual ? "Reset from form" : "Edit JSON";
    $("#review").hidden = !!reviewed;
    $("#edit-json").hidden = deleting || !!reviewed;
    send.className = deleting ? "danger" : "primary";
    $("#revise").hidden = send.hidden = !reviewed;
    send.textContent = deleting ? "Delete mirror" : current ? "Apply changes" : "Create " + kinds[path];
    error.hidden = true;
    dialog.scrollTop = editor.scrollTop = 0;
  }

  function showError(message) {
    error.textContent = message;
    error.hidden = false;
    error.scrollIntoView({block: "nearest"});
  }

  async function grants(signal) {
    const status = $("#gate-status");
    status.textContent = "Checking account grants…";
    try {
      const {spec} = await api("feature_gate", {signal});
      if (signal.aborted) return;
      status.textContent = "Feature set · " + (spec.featureSet || "Default");
      for (const input of dialog.querySelectorAll("[data-gate]")) {
        const granted = spec.featureGates?.[input.dataset.gate] === true;
        input.disabled = !granted;
        if (granted) input.nextElementSibling.textContent = "Account granted. The regional API must also allow test controls.";
      }
    } catch {
      if (!signal.aborted) status.textContent = "Account grants unavailable. Restricted upgrade controls are disabled.";
    }
  }

  async function choices(signal) {
    if (current) {
      const eligible = Object.entries(current.status?.eligibleChannels || {});
      for (const [name, version] of eligible) $("#channels").append(new Option(version, name));
      $("#lookup-status").textContent = eligible.length ? "Eligible channels · " + eligible.map(([k,v]) => k + " (" + v + ")").join(", ") :
        "No eligible channel changes reported.";
      return;
    }
    const [channels, configs, reservations] = await Promise.allSettled([
      api("channels", {signal}), collection("oidc_configs", signal), collection("dns_reservations", signal)
    ]);
    if (signal.aborted) return;
    const hints = [];
    if (channels.status === "fulfilled") {
      for (const c of channels.value.items) $("#channels").append(new Option(c.default?.version || "", c.name));
      if (!channels.value.items.length) hints.push("No channels available.");
    } else hints.push("Could not load channels. Enter a channel name.");
    const issuers = $("#issuers");
    issuers.replaceChildren(new Option("Choose an OIDC config", ""));
    if (configs.status === "fulfilled") {
      for (const {metadata, spec} of configs.value.filter(availableIssuer)) {
        issuers.add(new Option(metadata.name + " · " + spec.type, metadata.uid));
      }
      if (issuers.length === 1) {
        $("#issuer-status").textContent = "No available configs. Create an OIDC config in Account, then reopen this form.";
      }
    } else {
      $("#issuer-status").textContent = "Could not list OIDC configs. Check ListOIDCConfigs access or enter a known UID in Edit JSON.";
    }
    if (reservations.status === "fulfilled") {
      for (const {metadata, status} of reservations.value) {
        if (metadata.deletionTimestamp || metadata.labels?.["seaplane.io/claimed-by-cluster-uid"]) continue;
        if (status?.phase !== "Ready" || !status.baseDomain || !status.internalHostedClusterName) continue;
        const option = new Option(status.baseDomain, metadata.uid);
        option.dataset.internal = status.internalHostedClusterName;
        $("#reservations").append(option);
      }
    } else hints.push("Could not load DNS reservations. You can enter a UID.");
    $("#lookup-status").textContent = hints.join(" ");
  }

  $(".draft-actions").append(copyButton(() => editor.value));
  form.onsubmit = event => event.preventDefault();
  form.oninput = generate;
  editor.oninput = () => { error.hidden = true; };
  $("#edit-json").onclick = () => {
    if (manual && editor.value !== original && !confirm("Discard your JSON edits and regenerate from the form?")) return;
    infrastructure?.stopLookup();
    manual = !manual;
    if (manual) original = editor.value;
    else generate();
    display();
    if (manual) editor.focus();
  };
  $("#review").onclick = () => {
    if (!manual && method !== "DELETE" && !form.reportValidity()) return;
    try {
      const text = editor.value;
      const custom = infrastructure?.review(text);
      if (!manual && !text) return showError(error.textContent);
      if (path === "image_mirrors") {
        reviewed = method === "DELETE" ? {name: current.id} : reviewMirror(text, current);
      } else if (current) {
        const draft = JSON.parse(text);
        const changes = patchChanges(current.spec, draft);
        if (path === "nodepools") validatePool(draft.spec, current.spec);
        if (path === "clusters") validateRegistries(draft.spec, current.spec);
        checkEdit(draft.spec, path);
        reviewed = {text, name: current.metadata.name, changes};
      } else {
        reviewed = {text, custom, name: validateBody(path, text, cluster)};
      }
      display();
      // A double-click on Review must not also press Create.
      send.disabled = true;
      armTimer = setTimeout(() => { send.disabled = false; }, 600);
      $("#revise").focus();
    } catch (e) {
      showError(e.message);
    }
  };
  $("#revise").onclick = () => { reviewed = null; display(); };
  $("#cancel").onclick = () => dialog.close();
  dialog.oncancel = event => { if ($("#cancel").disabled) event.preventDefault(); };
  dialog.onclose = () => {
    clearTimeout(armTimer);
    lookups.abort();
    form.reset();
    editor.value = original = "";
    reviewed = current = readSettings = null;
    $("#settings").replaceChildren();
    $("#patch-review").replaceChildren();
    schedule();
  };
  success.querySelector("button").onclick = () => { success.hidden = true; };
  send.onclick = async () => {
    if (!reviewed || send.disabled) return;
    send.disabled = $("#revise").disabled = $("#cancel").disabled = true;
    send.textContent = "Sending…";
    let result;
    try {
      if (path === "image_mirrors" || path === "nodepools") {
        await verifyIdentity(api, resourcePath("clusters", cluster.metadata.name), cluster);
      }
      if (current) {
        const mirror = path === "image_mirrors";
        const latest = mirror ? await api(endpoint) : await verifyIdentity(api, endpoint, current);
        if (path === "nodepools") checkPoolParent(latest, cluster);
        const changed = mirror ? differences(current, latest).length : differences(current.spec, latest.spec).length;
        if (changed) {
          throw new Error("The resource changed while you were editing. Copy your draft, refresh and review the new values.");
        }
      }
      await infrastructure?.recheck(reviewed.text);
      result = await api(endpoint, {method, body: reviewed.text});
    } catch (e) {
      reviewed = null;
      display();
      showError(e.message);
      return;
    } finally {
      send.disabled = $("#revise").disabled = $("#cancel").disabled = false;
    }
    const message = success.querySelector("span");
    message.textContent = (method === "DELETE" ? "Deleted " : current ? "Updated " : "Created ") + kinds[path] + " " + reviewed.name + ". ";
    if (path === "clusters") {
      const link = document.createElement("a");
      link.href = "#cluster/" + encodeURIComponent(reviewed.name);
      link.textContent = "View cluster";
      message.append(link);
      if (!current && result?.metadata?.uid) {
        const pool = document.createElement("button");
        pool.textContent = "Create node pool";
        pool.onclick = () => openPool(result);
        message.append(" ", pool);
      }
    }
    if (path === "oidc_configs") {
      if (result?.metadata?.uid) message.append("UID " + result.metadata.uid);
      if (result?.spec?.issuerUrl) message.append(" · Issuer " + result.spec.issuerUrl);
    }
    success.hidden = false;
    dialog.close();
    if (path !== "oidc_configs" || !document.querySelector("#inventory")) refresh();
  };

  function openPool(parent) {
    open("nodepools", parent);
    form.elements.namedItem("name").value = "workers";
    const arn = parent.spec?.hostedCluster?.platform?.aws?.rolesRef?.nodePoolManagementARN;
    const prefix = arn?.match(/:role\/([^/]+)-node-pool-management$/)?.[1];
    if (prefix) {
      form.elements.aws.checked = true;
      form.elements.aws.dispatchEvent(new Event("change"));
      form.elements.instanceProfile.value = prefix + "-ROSA-Worker-Role";
      form.elements.instanceType.value = "m5.xlarge";
    }
    generate();
  }

  function open(resource, parent, existing, remove = false) {
    path = resource;
    current = existing;
    const mirror = path === "image_mirrors";
    method = mirror && remove ? "DELETE" : current ? "PATCH" : "POST";
    endpoint = mirror ? resourcePath("clusters", parent.metadata.name) + "/" + path : path;
    if (current) endpoint = mirror ? endpoint + "/" + segment(current.id) : resourcePath(path, current.metadata.name);
    readSettings = settings($("#settings"), path, current);
    $("#name-field").hidden = form.elements.namedItem("name").disabled = !!current;
    cluster = parent;
    manual = false;
    reviewed = null;
    $("#endpoint").textContent = method + " /api/v0/" + endpoint;
    $("#name-label").textContent = mirror ? "Mirror ID" : parent ? "Pool name for " + parent.metadata.name : "Name";
    group("infra-fields", !current && path === "clusters");
    group("cluster-fields", !current && path === "clusters");
    group("pool-fields", path === "nodepools");
    group("mirror-fields", mirror);
    form.elements.source.disabled = !!current;
    form.elements.source.value = mirror && current ? current.source : "";
    form.elements.mirrors.value = mirror && current ? current.mirrors.join("\n") : "";
    const np = current?.spec?.nodePool;
    form.elements.scaling.value = np?.autoScaling ? "auto" : "fixed";
    form.elements.replicas.value = np?.replicas ?? defaultReplicas;
    form.elements.min.value = np?.autoScaling?.min ?? 0;
    form.elements.max.value = np?.autoScaling?.max ?? 3;
    group("oidc-fields", path === "oidc_configs");
    group("aws-fields", !current && ["clusters", "nodepools"].includes(path));
    group("pool-toggle", path === "nodepools");
    group("cluster-aws", path === "clusters");
    group("cluster-zone", path === "clusters");
    group("pool-aws", path === "nodepools");
    form.scrollTop = 0;
    infrastructure = null;
    lookups = new AbortController();
    if (!current && (path === "clusters" || path === "nodepools")) {
      suggestAWS(form, parent, lookups.signal, generate);
    }
    $("#lookup-status").textContent = $("#gate-status").textContent = "";
    if (path === "clusters") {
      $("#channels").replaceChildren();
      $("#issuers").replaceChildren(new Option("Loading OIDC configs…", ""));
      $("#issuer-status").textContent = "";
      $("#reservations").replaceChildren();
      $("#lookup-status").textContent = current ? "Loading eligible channels…" : "Loading channels, OIDC configs and DNS reservations…";
      grants(lookups.signal);
      const ready = choices(lookups.signal);
      if (!current) infrastructure = infrastructureForm(form, lookups.signal, ready, generate);
    }
    display();
    generate();
    dialog.showModal();
    schedule();
    return infrastructure;
  }

  return open;
}
