// Field paths are relative to spec. Only paths from this catalog become controls.
const clusterAWS = "hostedCluster.platform.aws.";
const poolAWS = "nodePool.platform.aws.";
const tags = ["tags", "AWS tags", "map", "One key=value per line. Replaces the full tag map."];

const networking = "hostedCluster.networking.";
const capabilities = "ImageRegistry, openshift-samples, Insights, baremetal, Console, NodeTuning, Ingress";
const config = "hostedCluster.configuration.";
const registry = config + "image.registrySources.";
const requiredRegistries = ["image-registry.openshift-image-registry.svc:5000", "quay.io", "registry.redhat.io", "registry.access.redhat.com"];
const clusterGroups = {
  "Proxy and trust": [
    [config + "proxy.httpProxy", "HTTP proxy", "string"],
    [config + "proxy.httpsProxy", "HTTPS proxy", "string"],
    [config + "proxy.noProxy", "No proxy", "string", "Comma-separated exclusions."],
    ["additionalTrustBundle", "Additional trust bundle", "pem", "Paste PEM certificates. Leave blank to preserve the redacted bundle. Type CLEAR to remove it.", ""]
  ],
  "Registry policy": [
    [config + "image.allowedRegistriesForImport", "Allowed imports", "imports", "One domain per line. Append a space and insecure if needed."],
    [registry + "allowedRegistries", "Allowed registries", "list", "Include " + requiredRegistries.join(", ") + "."],
    [registry + "blockedRegistries", "Blocked registries", "list", "Use an allowlist or a blocklist."],
    [registry + "insecureRegistries", "Insecure registries", "list", "Comma-separated."],
    ["registryAdditionalTrustedCA", "Registry CA certificates", "certificates", "JSON object mapping registry hosts to PEM strings. Keys merge on update. Enter null to clear the map."],
    ["properties.zero_egress", "Zero egress", ["true","false"], "Requires regional service mirrors.", "create"]
  ],
  "Network and DNS": [
    [networking + "networkType", "Network type", ["OVNKubernetes", "Other", "Calico", "OpenShiftSDN"], "", "create"],
    [networking + "machineNetwork", "Machine CIDRs", "cidrs", "Separate multiple ranges with commas.", "create"],
    [networking + "clusterNetwork", "Pod CIDR", "pods", "Optional host prefix after a space, e.g. 10.132.0.0/14 23", "create"],
    [networking + "serviceNetwork", "Service CIDRs", "cidrs", "", "create"],
    [networking + "allocateNodeCIDRs", "Allocate node CIDRs", ["Enabled","Disabled"], "Enable only for network type Other.", "create"],
    [networking + "apiServer.allowedCIDRBlocks", "API server allowed CIDRs", "list", "Comma-separated. Enforcement depends on the platform.", "create"],
    [networking + "apiServer.advertiseAddress", "API server advertise address", "text", "", "create"],
    [networking + "apiServer.port", "API server port", "port", "", "create"],
    ["hostedCluster.dns.baseDomainPrefix", "Base domain prefix", "string", "The service supplies the base domain.", "create"]
  ],
  "Capabilities and etcd backups": [
    ["hostedCluster.capabilities.enabled", "Enable capabilities", "list", capabilities, "create"],
    ["hostedCluster.capabilities.disabled", "Disable capabilities", "list", capabilities, "create"],
    ["hostedCluster.etcd.managed.backup", "Backup KMS key ARN", "kms", "Applies to etcd backup artifacts.", "create"]
  ],
  "AWS tags": [tags],
  "AWS connectivity": [
    [clusterAWS + "additionalAllowedPrincipals", "PrivateLink principal ARNs", "list", "One per line or comma-separated, up to 25."],
    [clusterAWS + "terminationHandlerQueueURL", "Spot interruption queue URL", "string", "Optional existing SQS queue in the cluster region."]
  ],
  "Release stream": [
    ["channel", "Channel", "text", "Use an eligible regional channel.", "edit"]
  ]
};

const poolGroups = {
  "Labels, taints and tags": [
    ["labels", "Node labels", "map", "One key=value per line. Clear all lines to remove labels."],
    ["nodePool.taints", "Taints", "taints", "One per line, e.g. dedicated=gpu:NoSchedule"],
    tags
  ],
  "Repair and upgrades": [
    ["autoRepair", "Auto-repair", "bool", "Defaults to enabled."],
    ["maxUnavailable", "Max unavailable", "budget", "Node count or percentage, e.g. 25%"],
    ["maxSurge", "Max surge", "budget", "For replacement upgrades only."],
    ["nodePool.nodeDrainTimeout", "Node drain timeout", "duration", "For example, 30m or 1h30m"],
    ["nodePool.nodeVolumeDetachTimeout", "Volume detach timeout", "duration", "For example, 5m"]
  ],
  "Images and storage": [
    ["ec2InstanceMetadataHttpTokens", "IMDS tokens", ["required", "optional"], "Defaults to required.", "create"],
    [poolAWS + "imageType", "Worker OS", ["Linux","Windows"], "Windows requires amd64.", "create"],
    [poolAWS + "rootVolume.size", "Root volume (GiB)", "integer", "Minimum 8 GiB. Type and encryption are service managed.", "create"],
    [poolAWS + "ami", "Custom AMI", "string", "Overrides automatic image selection."],
    [poolAWS + "securityGroups", "Extra security group IDs", "ids", "Comma-separated group IDs."]
  ],
  "Placement and Spot": [
    [poolAWS + "placement.marketType", "Market", ["OnDemand","Spot","CapacityBlocks"]],
    [poolAWS + "placement.spot.maxPrice", "Spot maximum price", "price", "Optional hourly price in USD."],
    [poolAWS + "placement.tenancy", "Tenancy", ["default","dedicated","host"]],
    [poolAWS + "placement.capacityReservation.id", "Capacity reservation ID", "text"],
    [poolAWS + "placement.capacityReservation.preference", "Reservation preference", ["Open","None","CapacityReservationsOnly"]]
  ],
  "Worker instances": [
    ["nodePool.platform.aws.instanceType", "Instance type", "text", "", "edit"],
    ["nodePool.platform.aws.instanceProfile", "Instance profile", "text", "", "edit"],
    ["nodePool.platform.aws.subnet.id", "Subnet ID", "text", "", "edit"]
  ]
};

function at(object, key) {
  return key.split(".").reduce((o, k) => o?.[k], object);
}

function set(object, key, value) {
  const keys = key.split(".");
  const leaf = keys.pop();
  for (const name of keys) object = object[name] ??= {};
  object[leaf] = value;
}

export function format(value, type) {
  if (value == null || type === "pem") return "";
  if (type === "certificates") return JSON.stringify(value, null, 2);
  if (type === "imports") return value.map(v => v.domainName + (v.insecure ? " insecure" : "")).join("\n");
  if (type === "list") return value.join(", ");
  if (type === "ids") return value.every(v => v.id && !v.filters) ? value.map(v => v.id).join(", ") : JSON.stringify(value);
  if (type === "map") return Object.entries(value).map(([k, v]) => k + "=" + v).join("\n");
  if (type === "taints") return value.map(t => t.key + "=" + (t.value || "") + ":" + t.effect).join("\n");
  return String(value);
}

export function parse(value, type) {
  const lines = value.split("\n").map(v => v.trim()).filter(Boolean);
  if (type === "pem") {
    if (value === "CLEAR") return "";
    if (!value.startsWith("-----BEGIN CERTIFICATE-----") || value.includes("PRIVATE KEY")) throw new Error("Provide PEM certificates only.");
    return value;
  }
  if (type === "certificates") {
    const map = JSON.parse(value);
    if (map !== null && (Array.isArray(map) || typeof map !== "object" || Object.values(map).some(v =>
      typeof v !== "string" || !v.startsWith("-----BEGIN CERTIFICATE-----") || v.includes("PRIVATE KEY")))) {
      throw new Error("Provide a registry to PEM object.");
    }
    return map;
  }
  if (type === "imports") return lines.map(line => {
    const [domainName, flag, extra] = line.split(/\s+/);
    if (extra || (flag && flag !== "insecure")) throw new Error("Use a domain with the optional word insecure.");
    return {domainName, insecure: flag === "insecure"};
  });
  if (type === "string" || Array.isArray(type)) return value;
  if (type === "list") return value.split(/[,\n]/).map(v => v.trim()).filter(Boolean);
  if (type === "port") {
    const n = parse(value, "integer");
    if (n < 1 || n > 65535) throw new Error("Use a port between 1 and 65535.");
    return n;
  }
  if (type === "cidrs") return parse(value, "list").map(cidr => ({cidr}));
  if (type === "pods") {
    const [cidr, prefix, extra] = value.split(/\s+/);
    if (extra || (prefix && !/^2[3-6]$/.test(prefix))) throw new Error("Use CIDR and optional host prefix 23–26.");
    return [prefix ? {cidr, hostPrefix: Number(prefix)} : {cidr}];
  }
  if (type === "kms") {
    if (!/^arn:(aws|aws-cn|aws-us-gov):kms:[a-z0-9-]+:\d{12}:key\/[a-zA-Z0-9-]+$/.test(value)) throw new Error("Enter a KMS key ARN.");
    return {platform: "AWS", aws: {kmsKeyARN: value}};
  }
  if (type === "ids") {
    if (value.startsWith("[")) return JSON.parse(value);
    return value.split(",").map(v => v.trim()).filter(Boolean).map(id => ({id}));
  }
  if (type === "price") {
    if (value && (!/^\d+(?:\.\d+)?$/.test(value) || Number(value) < 0.001)) throw new Error("Use a decimal price of at least 0.001.");
    return value;
  }
  if (type === "map") {
    const pairs = lines.map(line => {
      const i = line.indexOf("=");
      if (i <= 0) throw new Error("Use one key=value pair per line.");
      return [line.slice(0, i), line.slice(i + 1)];
    });
    const map = Object.fromEntries(pairs);
    if (Object.keys(map).length !== pairs.length) throw new Error("Duplicate key.");
    return map;
  }
  if (type === "taints") return lines.map(line => {
    const parts = /^([^:=\s]+)(?:=([^:\s]*))?:(NoSchedule|NoExecute|PreferNoSchedule)$/.exec(line);
    if (!parts) throw new Error("Use key=value:NoSchedule, NoExecute or PreferNoSchedule.");
    return {key: parts[1], value: parts[2] || "", effect: parts[3]};
  });
  if (type === "bool") return value ? value === "true" : null;
  if (type === "duration") {
    if (!value) return null;
    if (!/^(?:\d+(?:ms|s|m|h))+$/.test(value)) throw new Error("Enter a duration such as 15m.");
  }
  if (type === "budget") {
    if (!value) return null;
    if (/^(?:100|[1-9]?\d)%$/.test(value)) return value;
    return parse(value, "integer");
  }
  if (type === "integer") {
    if (!/^\d+$/.test(value) || Number(value) > 2147483647) throw new Error("Enter a non-negative integer.");
    return Number(value);
  }
  if (!value) throw new Error("A value is required.");
  return value;
}

export function validateRegistries(spec, existing) {
  const sources = {...at(existing, registry.slice(0, -1)), ...at(spec, registry.slice(0, -1))};
  const {allowedRegistries: allow = [], blockedRegistries: block = []} = sources;
  if (allow.length && block.length) throw new Error("Use either allowed or blocked registries.");
  if (allow.length && requiredRegistries.some(r => !allow.includes(r))) throw new Error("Include all required platform registries in the allowlist.");
}

export function settings(container, path, current) {
  const groups = path === "clusters" ? clusterGroups : path === "nodepools" ? poolGroups : {};
  const controls = [];
  container.replaceChildren();
  for (const [title, fields] of Object.entries(groups)) {
    const section = document.createElement("details");
    const summary = document.createElement("summary");
    summary.textContent = title;
    section.append(summary);
    for (const [key, label, type, hint, mode] of fields) {
      if ((current && mode === "create") || (!current && mode === "edit")) continue;
      const wrap = document.createElement("label");
      const options = type === "bool" ? ["true","false"] : Array.isArray(type) ? type : null;
      const multiline = ["map","taints","list","imports","pem","certificates"].includes(type);
      const input = document.createElement(options ? "select" : multiline ? "textarea" : "input");
      if (options) {
        input.add(new Option("Default", ""));
        for (const v of options) input.add(new Option(type === "bool" ? (v === "true" ? "Enabled" : "Disabled") : v, v));
      }
      input.spellcheck = false;
      input.dataset.field = key;
      input.autocomplete = "off";
      const stored = at(current?.spec, key);
      const initial = format(stored, type);
      if (options && initial && !options.includes(initial)) input.add(new Option(initial, initial));
      input.value = initial;
      if (key === "channel") input.setAttribute("list", "channels");
      wrap.append(label, input);
      if (hint) {
        const small = document.createElement("small");
        small.textContent = hint;
        wrap.append(small);
      }
      section.append(wrap);
      controls.push({key, label, type, initial, input});
    }
    if (section.childElementCount > 1) container.append(section);
  }
  if (current && path === "clusters") container.lastChild.open = true;

  return spec => {
    for (const {key, label, type, initial, input} of controls) {
      if (initial === input.value) continue;
      try {
        set(spec, key, parse(input.value.trim(), type));
      } catch (e) {
        throw new Error(label + " · " + e.message);
      }
    }
  };
}
