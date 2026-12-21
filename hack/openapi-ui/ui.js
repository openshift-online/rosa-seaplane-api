const phases = {Ready: "green", Provisioning: "blue", WaitingForPlacement: "amber", WaitingForCluster: "amber", Deleting: "gray"};
const phaseOf = resource => resource.metadata?.deletionTimestamp ? "Deleting" : resource.status?.phase || "Unknown";
const words = text => text.replace(/([a-z])([A-Z])/g, (_, a, b) => a + " " + b.toLowerCase());

// Append API values as text, including error messages and raw JSON.
function el(tag, className, ...children) {
  const node = document.createElement(tag);
  node.className = className;
  node.append(...children.map(value => value === undefined || value === null || value === "" ? "—" : value));
  return node;
}

function link(text, href) {
  const node = el("a", "", text);
  node.href = href;
  return node;
}

function table(columns, rows) {
  const head = el("tr", "", ...columns.map(label => el("th", "", label)));
  const body = rows.map(row => el("tr", "", ...row.map(value => el("td", "", value))));
  return el("div", "scroll", el("table", "", el("thead", "", head), el("tbody", "", ...body)));
}

function age(timestamp) {
  const created = Date.parse(timestamp);
  if (!Number.isFinite(created)) return "—";
  const seconds = Math.max(0, (Date.now() - created) / 1000);
  const [unit, size] = [["d", 86400], ["h", 3600], ["m", 60], ["s", 1]].find(([, size]) => seconds >= size) || ["s", 1];
  const time = el("time", "", Math.floor(seconds / size) + unit);
  time.title = new Date(timestamp).toLocaleString();
  return time;
}

function badge(text, color = "gray") {
  return el("span", "badge " + color, text);
}

function phase(resource) {
  const value = phaseOf(resource);
  const result = el("div", "phase", badge(words(value), phases[value]));
  if (resource.status?.conditions?.some(c => c.type === "Degraded" && c.status === "True")) {
    result.append(badge("Degraded", "red"));
  }
  return result;
}


function facts(fields) {
  return el("dl", "panel facts", ...fields.map(([key, value]) => el("div", "", el("dt", "", key), el("dd", "", value))));
}


function copyButton(getText, label = "Copy JSON") {
  const copy = el("button", "", label);
  copy.onclick = async () => {
    try {
      await navigator.clipboard.writeText(getText());
      copy.textContent = "Copied";
    } catch {
      copy.textContent = "Copy unavailable";
    }
    setTimeout(() => { copy.textContent = label; }, 1800);
  };
  return copy;
}

function rawJSON(cluster) {
  const text = JSON.stringify(cluster, null, 2);
  return el("div", "raw", copyButton(() => text), el("pre", "", text));
}

function comparison(rows, headings) {
  const cell = value => value === undefined ? "—" : el("code", "", JSON.stringify(value));
  if (!rows.length) return el("p", "notice", "No differences.");
  const result = table(["Field", ...headings], rows.map(r => [el("code", "", r.path), cell(r.before), cell(r.after)]));
  result.querySelectorAll("tbody tr").forEach((row, i) => { row.dataset.kind = rows[i].kind; });
  return result;
}


async function api(path, {query = "", signal, body, revision, method = body === undefined ? "GET" : "POST"} = {}) {
  const headers = {"X-OpenAPI-Token": document.querySelector("#console").dataset.token};
  if (revision !== undefined) headers["If-Match"] = '"' + revision + '"';
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const uncertain = "Could not confirm the write. Check the resource before trying again.";
  let response;
  try {
    response = await fetch("/api/v0/" + path + query, {method, signal, headers, body, redirect: "error"});
  } catch (e) {
    if (method !== "GET") throw new Error(uncertain);
    throw e;
  }
  if (!response.ok) {
    // Headers may have arrived even when reading the error body fails.
    let message = await response.text().catch(() => "");
    try {
      const status = JSON.parse(message);
      const causes = status.details?.causes?.map(c => [c.field, c.message].filter(Boolean).join(" · ")) || [];
      message = [status.message || message, ...causes].join("\n");
    } catch { /* Local proxy errors are text. */ }
    if (method !== "GET" && (response.status === 408 || response.status >= 500)) message += "\n" + uncertain;
    if (response.status === 409 && revision) message += " Refresh to review the latest revision.";
    const detail = message.trim();
    throw Object.assign(new Error(method + " /" + path + " returned " + response.status + (detail ? " · " + detail : "")), {status: response.status});
  }
  // An empty or truncated success response must not prompt a second create.
  if (method !== "GET") return response.json().catch(() => null);
  return response.json();
}

// The list APIs return full objects, sorted here across all pages.
async function collection(path, signal, params = {}) {
  const items = [];
  while (true) {
    const query = new URLSearchParams({...params, limit: 100, offset: items.length});
    const page = await api(path, {signal, query: "?" + query});
    if (!page.items?.length) break;
    items.push(...page.items);
    if (items.length >= (page.total ?? 0)) break;
  }
  return items.sort((a, b) => a.metadata.name.localeCompare(b.metadata.name));
}

export {age, api, badge, collection, comparison, copyButton, el, facts, link, phase, phaseOf, rawJSON, table, words};
