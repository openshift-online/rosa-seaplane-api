// Temporary local lookups. Each input accepts custom values independently of AWS access.
async function options(path, signal, status, label) {
  status.textContent = "Loading " + label + "…";
  try {
    const headers = {"X-OpenAPI-Token": document.querySelector("#console").dataset.token};
    const response = await fetch("/local/aws/" + path, {headers, signal, redirect: "error"});
    if (!response.ok) throw new Error();
    const items = await response.json();
    if (signal.aborted) return;
    status.textContent = items.length ? "" : "No matching " + label + ". Enter a custom value.";
    return items;
  } catch {
    if (!signal.aborted) status.textContent = "Could not load " + label + ". Enter a custom value.";
  }
}

function networkOption({id, name, cidr, zone, isDefault}) {
  const label = [name, cidr, zone, isDefault && "Default"].filter(Boolean).join(" · ");
  return new Option(label, id);
}

export function suggestAWS(form, parent, signal, regenerate) {
  const {vpc, prefix, subnet, zone, aws} = form.elements;
  const subnetStatus = form.querySelector("#subnet-status");
  const validVPC = /^vpc-[0-9a-f]{8}([0-9a-f]{9})?$/;
  let subnets = [], request;

  function setZone() {
    const match = subnets.find(item => item.id === subnet.value.trim());
    if (match?.zone || zone.readOnly) zone.value = match?.zone || "";
    zone.readOnly = !!match?.zone;
    zone.required = !zone.readOnly;
  }

  async function loadSubnets(id) {
    request?.abort();
    request = new AbortController();
    const active = AbortSignal.any([signal, request.signal]);
    subnets = [];
    subnet.list.replaceChildren();
    zone.list.replaceChildren();
    if (!validVPC.test(id)) {
      subnetStatus.textContent = parent ? "No parent VPC ID. Enter a subnet ID." : "Choose a VPC to see its subnets.";
      return;
    }
    const items = await options("subnets?vpc=" + id, active, subnetStatus, "subnets");
    if (!items || active.aborted) return;
    subnets = items;
    subnet.list.replaceChildren(...items.map(networkOption));
    if (parent) {
      if (items.length) subnetStatus.textContent = "Subnets in " + id + ". Clear the field to see all choices.";
      return;
    }
    const zones = new Set(items.map(item => item.zone).filter(Boolean));
    zone.list.replaceChildren(...Array.from(zones, z => new Option(z, z)));
    // Reconcile an ID typed during the request without changing a reviewed or edited draft.
    if (!form.hidden && subnet.value) {
      const previous = zone.value;
      setZone();
      if (zone.value !== previous) regenerate();
    }
  }

  subnet.list.replaceChildren();
  subnetStatus.textContent = "";
  if (parent) {
    const network = parent.spec?.hostedCluster?.platform?.aws?.cloudProviderConfig;
    subnet.value = network?.subnet?.id || "";
    aws.addEventListener("change", () => loadSubnets(network?.vpc), {signal, once: true});
    return;
  }

  prefix.list.replaceChildren();
  vpc.list.replaceChildren();
  const prefixStatus = form.querySelector("#prefix-status");
  options("role-prefixes", signal, prefixStatus, "role prefixes").then(items => {
    if (!items || signal.aborted) return;
    prefix.list.replaceChildren(...items.map(p => new Option(p, p)));
    if (!items.length) prefixStatus.textContent = "No prefix matched all seven operator roles. Typing a prefix only fills in ARNs. If you need roles for your OIDC config, use rosa create operator-roles.";
  });
  options("vpcs", signal, form.querySelector("#vpc-status"), "VPCs").then(items => {
    if (items && !signal.aborted) vpc.list.replaceChildren(...items.map(networkOption));
  });

  setZone();
  loadSubnets("");
  let previous = "";
  vpc.addEventListener("input", () => {
    const id = vpc.value.trim();
    if (id === previous) return;
    if (previous) subnet.value = zone.value = "";
    previous = id;
    loadSubnets(id);
    setZone();
  }, {signal});
  subnet.addEventListener("input", setZone, {signal});
}
