// Only use API resource names and IDs as single path segments.
export function segment(name) {
  if (!/^[a-zA-Z0-9][a-zA-Z0-9._-]*$/.test(name)) throw new Error("Enter a valid resource name or ID.");
  return encodeURIComponent(name);
}

export function claim(resource) {
  return resource.metadata.labels?.["seaplane.io/claimed-by-cluster-uid"];
}

export function deletable(resource) {
  return !!resource.metadata.uid && !claim(resource) && !resource.metadata.deletionTimestamp;
}

export function registerRole({prefix, path, configurationRevision}) {
  if (!/^[A-Za-z0-9_+=,.@-]+$/.test(prefix) || (prefix + "-HCP-ROSA-Installer-Role").length > 64) {
    throw new Error("Enter a valid installer role prefix.");
  }
  if (!path.startsWith("/") || !path.endsWith("/") || path === "//" || path.length > 512 || /[?*\s]/.test(path)) {
    throw new Error("Use an IAM path such as / or /rosa/.");
  }
  if (!/^[a-f0-9]{64}$/.test(configurationRevision)) throw new Error("Enter the 64-character configuration revision from installer role setup.");
  return {method:"POST", path:"cloud_discovery/aws-probe-role-association",
    body:{metadata:{name:"installer"}, spec:{prefix, path, configurationRevision}}};
}
