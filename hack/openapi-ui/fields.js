// Field paths are relative to spec. Only paths from this catalog become controls.
const tags = ["tags", "AWS tags", "map", "One key=value per line. Replaces the full tag map."];

const clusterGroups = {
  "AWS tags": [tags],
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
  if (value == null) return "";
  if (type === "map") return Object.entries(value).map(([k, v]) => k + "=" + v).join("\n");
  if (type === "taints") return value.map(t => t.key + "=" + (t.value || "") + ":" + t.effect).join("\n");
  return String(value);
}

export function parse(value, type) {
  const lines = value.split("\n").map(v => v.trim()).filter(Boolean);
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
      const multiline = ["map","taints"].includes(type);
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
