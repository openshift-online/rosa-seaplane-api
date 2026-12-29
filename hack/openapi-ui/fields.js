// Field paths are relative to spec. Only paths from this catalog become controls.
const clusterAWS = "hostedCluster.platform.aws.";
const poolAWS = "nodePool.platform.aws.";
const tags = ["tags", "AWS tags", "tags", "One key=value per line or a JSON object for keys containing = or significant spaces. Replaces the full tag map."];

const networking = "hostedCluster.networking.";
const capabilities = "ImageRegistry, openshift-samples, Insights, baremetal, Console, NodeTuning, Ingress";
const config = "hostedCluster.configuration.";
const registry = config + "image.registrySources.";
const requiredRegistries = ["image-registry.openshift-image-registry.svc:5000", "quay.io", "registry.redhat.io", "registry.access.redhat.com"];
const autoscaler = "hostedCluster.autoscaling.";
const scaleDown = autoscaler + "scaleDown.";
export const clusterGroups = {
  "Lifecycle and upgrades": [
    ["channel", "Channel", "text", "Eligible channels are suggested when available.", "edit"],
    ["upgradeAcknowledgements", "Upgrade acknowledgements", "list", "Provide the exact IDs requested by the API."],
    ["expirationTimestamp", "Expiration (UTC)", "date", "Automatically deletes the cluster. Clear to remove expiration."],
    ["deleteProtection", "Delete protection", "bool", "Blocks Delete cluster in this console. Other clients and expiration may still delete the cluster."],
    ["properties", "Cluster properties", "properties", "One key=value per line. Updates merge by key. Set zero_egress separately at creation."],
    ["pinVersion", "Pin OpenShift version", "string", "Clear the version to resume automatic selection.", "", "ClusterUpgradeVersionPin"],
    ["disableUpgrades", "Suspend automatic upgrades", "bool", "", "", "DisableAutomaticUpgrades"],
    ["hostedCluster.release.image", "Install image override", "text", "Mutually exclusive with a version pin.", "create", "RawInstallReleaseImage"]
  ],
  "Cluster autoscaler": [
    [autoscaler + "scaling", "Scaling policy", ["ScaleUpOnly", "ScaleUpAndScaleDown"]],
    [autoscaler + "maxNodesTotal", "Maximum nodes", "integer"],
    [autoscaler + "maxNodeProvisionTime", "Node provision timeout", "timeout"],
    [autoscaler + "maxPodGracePeriod", "Pod grace period (seconds)", "integer"],
    [autoscaler + "podPriorityThreshold", "Pod priority threshold", "signed"],
    [autoscaler + "balancingIgnoredLabels", "Labels ignored for balancing", "list"],
    [autoscaler + "expanders", "Expanders", "list", "LeastWaste, Priority, Random"],
    [autoscaler + "maxFreeDifferenceRatioPercent", "Free capacity difference (%)", "percent"],
    [autoscaler + "kubeClientBurst", "Kubernetes client burst", "integer"],
    [autoscaler + "kubeClientQPS", "Kubernetes client QPS", "signed"]
  ],
  "Scale-down behavior": [
    [scaleDown + "delayAfterAddSeconds", "Delay after adding nodes (seconds)", "integer"],
    [scaleDown + "delayAfterDeleteSeconds", "Delay after deleting nodes (seconds)", "integer"],
    [scaleDown + "delayAfterFailureSeconds", "Delay after failure (seconds)", "integer"],
    [scaleDown + "unneededDurationSeconds", "Unneeded duration (seconds)", "integer"],
    [scaleDown + "utilizationThresholdPercent", "Utilization threshold (%)", "percent"]
  ],
  "Scheduling and routes": [
    [config + "scheduler.profile", "Scheduler profile", ["LowNodeUtilization","HighNodeUtilization","NoScoring"]],
    [config + "ingress.componentRoutes", "Console routes", "routes", "One per line. Enter console or downloads, hostname and optional serving certificate Secret name, separated by spaces."],
    ["hostedCluster.autoNode", "Karpenter AWS role ARN", "karpenter", "Requires automatic node provisioning support."]
  ],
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
  "Advanced AWS": [
    [clusterAWS + "multiArch", "Multi-architecture", "bool", "Worker architecture is derived from instance type."],
    [clusterAWS + "sharedVPC", "Shared VPC", "object", "JSON object with rolesRef for the owner account."],
    [clusterAWS + "serviceEndpoints", "Service endpoints", "array", "JSON array of AWS service endpoint overrides."],
    [clusterAWS + "rolesRef", "Role ARN overrides", "object", "JSON object keyed by HyperShift role field."],
    [clusterAWS + "cloudProviderConfig.vpc", "VPC ID", "text", "", "edit"],
    [clusterAWS + "cloudProviderConfig.zone", "Availability zone", "text", "", "edit"],
    [clusterAWS + "cloudProviderConfig.subnet.id", "Subnet ID", "text", "", "edit"]
  ]
};

export const poolGroups = {
  "Labels, taints and tags": [
    ["labels", "Node labels", "map", "One key=value per line. Clear all lines to remove labels."],
    ["nodePool.taints", "Taints", "taints", "One per line, e.g. dedicated=gpu:NoSchedule"],
    tags
  ],
  "Repair and upgrades": [
    ["autoRepair", "Auto-repair", "bool", "Defaults to enabled."],
    ["maxUnavailable", "Max unavailable", "budget", "Node count or percentage, e.g. 25%"],
    ["maxSurge", "Max surge", "surge", "For replacement upgrades only."],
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
    [poolAWS + "placement.spot", "Saved Spot options", "resetSpot"],
    [poolAWS + "placement.spot.maxPrice", "Spot maximum price", "price", "Optional hourly price in USD."],
    [poolAWS + "placement.tenancy", "Tenancy", ["default","dedicated","host"]],
    [poolAWS + "placement.capacityReservation", "Saved capacity reservation", "reset"],
    [poolAWS + "placement.capacityReservation.id", "Capacity reservation ID", "reservation", "Clear the ID to use an untargeted preference."],
    [poolAWS + "placement.capacityReservation.preference", "Reservation preference", ["Open","None","CapacityReservationsOnly"]]
  ],
  "Release and configuration": [
    ["nodePool.release.image", "Release image", "string", "Overrides the parent image."],
    ["nodePool.config", "Configuration ConfigMaps", "references", "Comma-separated existing ConfigMap names."],
    ["nodePool.tuningConfig", "Tuning ConfigMaps", "references", "Comma-separated existing ConfigMap names."]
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
  if (type === "date") return new Date(value).toISOString().slice(0, 19);
  if (type === "karpenter") return value.provisionerConfig?.karpenter?.aws?.roleARN || "";
  if (type === "references") return value.map(v => v.name).join(", ");
  if (type === "properties") {
    const {zero_egress, ...other} = value;
    return format(other, "map");
  }
  if (type === "routes") return value.map(v => [v.name, v.hostname, v.servingCertKeyPairSecret?.name].filter(Boolean).join(" ")).join("\n");
  if (["array","object","certificates"].includes(type)) return JSON.stringify(value, null, 2);
  if (type === "imports") return value.map(v => v.domainName + (v.insecure ? " insecure" : "")).join("\n");
  if (type === "list") return value.join(", ");
  if (type === "ids") return value.every(v => v.id && !v.filters) ? value.map(v => v.id).join(", ") : JSON.stringify(value);
  if (type === "tags") {
    const ambiguous = Object.entries(value).some(([k,v]) => k.includes("=") || k.trim() !== k || v.trim() !== v);
    return ambiguous ? JSON.stringify(value, null, 2) : format(value, "map");
  }
  if (type === "map") return Object.entries(value).map(([k, v]) => k + "=" + v).join("\n");
  if (type === "taints") return value.map(t => t.key + "=" + (t.value || "") + ":" + t.effect).join("\n");
  return String(value);
}

export function parse(value, type) {
  const lines = value.split("\n").map(v => v.trim()).filter(Boolean);
  if (type === "date") return value ? new Date(value + "Z").toISOString() : null;
  if (type === "signed") {
    if (!/^-?\d+$/.test(value) || Number(value) < -2147483648 || Number(value) > 2147483647) throw new Error("Use a signed integer.");
    return Number(value);
  }
  if (type === "percent") {
    const n = parse(value, "integer");
    if (n > 100) throw new Error("Use a percentage from 0 to 100.");
    return n;
  }
  if (type === "references") return parse(value, "list").map(name => ({name}));
  if (type === "karpenter") return {provisionerConfig:{name:"Karpenter", karpenter:{platform:"AWS", aws:{roleARN:value}}}};
  if (type === "properties") {
    const properties = parse(value, "map");
    if (Object.hasOwn(properties, "zero_egress")) throw new Error("Use the create-only Zero egress option.");
    return properties;
  }
  if (type === "routes") return lines.map(line => {
    const [name, hostname, secret, extra] = line.split(/\s+/);
    if (!["console","downloads"].includes(name) || !hostname || extra) throw new Error("Enter a component, hostname and optional Secret name.");
    // The API merges into the old slice by index. Explicitly clear any old reference.
    return {name, hostname, namespace: "openshift-console", servingCertKeyPairSecret:{name:secret || ""}};
  });
  if (type === "array" || type === "object") {
    const parsed = JSON.parse(value);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed) !== (type === "array")) throw new Error("Enter a JSON " + type + ".");
    return parsed;
  }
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
    if (!value) throw new Error("Enter a price or remove the saved Spot options.");
    if (value.length > 20 || !/^\d+(?:\.\d+)?$/.test(value) || Number(value) < 0.001) throw new Error("Use a decimal price of at least 0.001 with at most 20 characters.");
    return value;
  }
  if (type === "reservation") {
    if (!value) return null;
    if (!/^cr-[a-f0-9]{17}$/.test(value)) throw new Error("Use cr- followed by 17 lowercase hexadecimal characters.");
    return value;
  }
  if (type === "tags" && value.startsWith("{")) {
    const tags = parse(value, "object");
    if (Object.values(tags).some(v => typeof v !== "string")) throw new Error("Tag values must be strings.");
    return tags;
  }
  if (type === "map" || type === "tags") {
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
  if (type === "duration" || type === "timeout") {
    // The cluster timeout is a string. Node pool durations are pointers.
    if (!value) return type === "timeout" ? "" : null;
    if (!/^(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))+$/.test(value)) throw new Error("Enter a duration such as 15m or 1.5s.");
  }
  if (type === "reset" && value === "Remove") return null;
  // The merged Go struct omits Spot options when maxPrice is empty.
  if (type === "resetSpot" && value === "Remove") return {maxPrice:""};
  if (type === "budget" || type === "surge") {
    if (!value) return null;
    const percent = type === "surge" ? /^(?:0|[1-9]\d*)%$/ : /^(?:100|[1-9]?\d)%$/;
    if (percent.test(value)) return value;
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
  if (allow?.length && block?.length) throw new Error("Use either allowed or blocked registries.");
  if (allow?.length && requiredRegistries.some(r => !allow.includes(r))) throw new Error("Include all required platform registries in the allowlist.");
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
    for (const [key, label, type, hint, mode, gate] of fields) {
      if ((current && mode === "create") || (!current && mode === "edit")) continue;
      const stored = at(current?.spec, key);
      const reset = type === "reset" || type === "resetSpot";
      if (reset && stored == null) continue;
      const wrap = document.createElement("label");
      const options = reset ? ["Remove"] : type === "bool" ? ["true","false"] : Array.isArray(type) ? type : null;
      const multiline = ["map","tags","taints","list","imports","pem","certificates","routes","properties","array","object"].includes(type);
      const input = document.createElement(options ? "select" : multiline ? "textarea" : "input");
      if (options) {
        // JSON null cannot reset a non-pointer Go boolean.
        if (!current || !["disableUpgrades", clusterAWS + "multiArch"].includes(key)) {
          input.add(new Option(reset ? "Keep" : "Default", ""));
        } else {
          input.add(new Option("Disabled", "false"));
        }
        for (const v of options) {
          if (v !== input.value) input.add(new Option(type === "bool" ? (v === "true" ? "Enabled" : "Disabled") : v, v));
        }
      }
      if (gate) {
        input.dataset.gate = gate;
        input.disabled = true;
        const note = document.createElement("small");
        note.textContent = "Requires an explicit " + gate + " grant.";
        wrap.append(note);
      }
      if (type === "date") {
        input.type = "datetime-local";
        input.step = "1";
      }
      input.spellcheck = false;
      input.dataset.field = key;
      input.autocomplete = "off";
      const initial = reset ? "" : format(stored, type);
      if (options && initial && !options.includes(initial)) input.add(new Option(initial, initial));
      input.value = initial || input.value;
      if (key === "channel") input.setAttribute("list", "channels");
      wrap.prepend(label, input);
      if (hint) {
        const small = document.createElement("small");
        small.textContent = hint;
        wrap.append(small);
      }
      section.append(wrap);
      // Read back the browser-normalized value (notably for datetime-local).
      controls.push({key, label, type, initial:input.value, input});
      if (reset) {
        input.oninput = () => {
          for (const child of controls) {
            if (child.key.startsWith(key + ".")) child.input.disabled = input.value === "Remove";
          }
        };
      }
    }
    if (section.childElementCount > 1) container.append(section);
  }
  if (current && path === "clusters") container.firstChild.open = true;
  if (container.childElementCount > 1) {
    const search = document.createElement("input");
    search.type = "search";
    search.placeholder = "Find a setting";
    search.setAttribute("aria-label", search.placeholder);
    search.oninput = event => {
      event.stopPropagation();
      const query = search.value.toLowerCase().trim();
      for (const section of container.querySelectorAll("details")) {
        const title = section.querySelector("summary").textContent.toLowerCase();
        for (const label of section.querySelectorAll("label")) {
          const key = label.querySelector("[data-field]").dataset.field;
          label.hidden = ![title, label.textContent, key].some(text => text.toLowerCase().includes(query));
        }
        section.hidden = !section.querySelector("label:not([hidden])");
        section.open = !!query && !section.hidden;
      }
    };
    container.prepend(search);
  }

  return spec => {
    for (const {key, label, type, initial, input} of controls) {
      if (input.disabled || initial === input.value) continue;
      try {
        let value = parse(input.value.trim(), type);
        if (type === "properties" || type === "certificates" || type === "object") {
          const previous = at(current?.spec, key) || {};
          if (value && Object.keys(previous).some(k => !(type === "properties" && k === "zero_egress") && !Object.hasOwn(value, k))) {
            throw new Error("Omitting keys cannot remove them from this merged object.");
          }
          if (value) value = Object.fromEntries(Object.entries(value).filter(([k,v]) => previous[k] !== v));
        }
        if (key === clusterAWS + "rolesRef") value = {...at(spec, key), ...value};
        set(spec, key, value);
      } catch (e) {
        throw new Error(label + " · " + e.message);
      }
    }
  };
}
