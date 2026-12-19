// Treat lists as a single value. Object keys and map entries have no ordering.
export function differences(before, after, {partial = false} = {}) {
  const rows = [];
  const object = v => v && typeof v === "object" && !Array.isArray(v);
  function visit(a, b, path) {
    if (a === b) return;
    if ((object(a) || a === undefined) && (object(b) || b === undefined)) {
      const keys = new Set([...Object.keys(b || {}), ...Object.keys(a || {})]);
      if (keys.size) {
        for (const key of [...keys].sort()) {
          if (partial && !Object.hasOwn(b || {}, key)) continue;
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
    const management = value.management ??= {};
    if (spec.autoRepair != null) management.autoRepair = spec.autoRepair;
    if (spec.maxSurge != null || spec.maxUnavailable != null) {
      const budget = rendered.management?.upgradeType === "InPlace" ?
        management.inPlace ??= {} : (management.replace ??= {}).rollingUpdate ??= {};
      if (spec.maxSurge != null) budget.maxSurge = spec.maxSurge;
      if (spec.maxUnavailable != null) budget.maxUnavailable = spec.maxUnavailable;
    }
  }
  return value;
}
