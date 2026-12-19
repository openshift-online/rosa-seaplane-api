// Field paths are relative to spec. Only paths from this catalog become controls.
const clusterGroups = {
  "Release stream": [
    ["channel", "Channel", "text", "Use an eligible regional channel.", "edit"]
  ]
};

const poolGroups = {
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

function format(value, type) {
  if (value == null) return "";
  return String(value);
}

function parse(value, type) {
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
      const input = document.createElement("input");
      input.dataset.field = key;
      input.autocomplete = "off";
      const stored = at(current?.spec, key);
      const initial = format(stored, type);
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
  if (current && container.firstChild) container.firstChild.open = true;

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
