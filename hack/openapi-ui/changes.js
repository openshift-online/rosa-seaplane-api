// Arrays are ordered. Objects nested inside them still compare by key.
function sameJSON(a, b) {
  if (a === b) return true;
  if (!a || !b || typeof a !== "object" || typeof b !== "object" || Array.isArray(a) !== Array.isArray(b)) return false;
  const keys = Object.keys(a);
  return keys.length === Object.keys(b).length && keys.every(k => Object.hasOwn(b, k) && sameJSON(a[k], b[k]));
}

// Treat lists as a single value. Object keys and map entries have no ordering.
export function differences(before, after, {partial = false, matches = false} = {}) {
  const rows = [];
  const object = v => v && typeof v === "object" && !Array.isArray(v);
  function visit(a, b, path) {
    if (a === b || (Array.isArray(a) && sameJSON(a, b))) {
      if (matches) rows.push({path, before:a, after:b, kind:"Match"});
      return;
    }
    if ((object(a) || a === undefined) && (object(b) || b === undefined)) {
      const keys = new Set([...Object.keys(b || {}), ...Object.keys(a || {})]);
      if (!keys.size && object(a) && object(b)) return;
      if (keys.size) {
        for (const key of [...keys].sort()) {
          if (partial && path !== "nodePool.nodeLabels" && !Object.hasOwn(b || {}, key)) continue;
          const read = value => Object.hasOwn(value || {}, key) ? value[key] : undefined;
          visit(read(a), read(b), path ? path + "." + key : key);
        }
        return;
      }
    }
    const kind = a === undefined ? "Added" : b === undefined ? "Missing" : "Changed";
    rows.push({path, before: a, after: b, kind});
  }
  visit(before, after, "");
  return rows;
}

// Compare the HyperShift subtree, projecting Seaplane's worker controls to
// their rendered locations. Keep the original API objects intact for inspection.
export function requestedSpec(resource, rendered, pool) {
  const spec = resource.spec;
  const value = structuredClone(pool ? spec.nodePool : spec.hostedCluster) || {};
  if (pool) {
    if (spec.labels) value.nodeLabels = spec.labels;
    else delete value.nodeLabels;
    const management = value.management ??= {};
    management.autoRepair = spec.autoRepair ?? true;
    if (spec.maxSurge != null || spec.maxUnavailable != null) {
      const budget = rendered.management?.upgradeType === "InPlace" ?
        management.inPlace ??= {} : (management.replace ??= {}).rollingUpdate ??= {};
      if (spec.maxSurge != null) budget.maxSurge = spec.maxSurge;
      if (spec.maxUnavailable != null) budget.maxUnavailable = spec.maxUnavailable;
    }
  }
  return value;
}

// AWS renders a list of tags. Compare by key so that inherited tags, customer
// overrides and system additions are visible separately, regardless of order.
export function renderedChanges(resource, snapshot, pool, cluster) {
  const requested = requestedSpec(resource, snapshot.spec, pool);
  const rendered = structuredClone(snapshot.spec);
  const aws = requested.platform?.aws;
  const actual = rendered.platform?.aws;
  if (aws) {
    const tags = {...(pool && cluster?.spec.tags), ...resource.spec.tags};
    if (Object.keys(tags).length) aws.resourceTags = tags;
    else delete aws.resourceTags;
  }
  if (Array.isArray(actual?.resourceTags)) {
    actual.resourceTags = Object.fromEntries(actual.resourceTags.map(tag => [tag.key, tag.value]));
  }
  return differences(requested, rendered, {matches:true});
}

// MergeSpecJSON replaces labels and tags in full. Other objects merge by key.
// Only compare supplied fields, including deletions in the replacement maps.
export function patchChanges(existing, draft) {
  if (!draft?.spec || typeof draft.spec !== "object" || Array.isArray(draft.spec) ||
      Object.keys(draft).some(k => k !== "spec")) throw new Error("Send only a spec object when editing.");
  const {tags, labels, ...fields} = draft.spec;
  const rows = differences(existing, fields, {partial: true});
  for (const [key, values] of Object.entries({tags, labels})) {
    if (values !== undefined) rows.push(...differences({[key]: existing[key]}, {[key]: values}));
  }
  if (!rows.length) throw new Error("Change a setting before reviewing the request.");
  return rows;
}
