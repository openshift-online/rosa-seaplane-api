import {copyButton, el, table} from "./ui.js";

const completingResource = /^(?:(?:oc|kubectl)\s+)?(?:get|describe)\s+\S*$/;
const verbs = ["api-resources", "clear", "connect", "describe", "get", "help", "logs", "use", "version", "whoami"];
const help = [
  ["get nodes -o wide", "List nodes with additional columns"],
  ["get pods -A", "List pods in all namespaces"],
  ["get pods -n default -l app=web", "Filter by namespace and label"],
  ["get deployment/web -o yaml", "Inspect a named resource as yaml or json"],
  ["describe pod/NAME -n default", "Inspect a resource and its events"],
  ["describe nodes", "Show up to 10 objects. Add --show-events=false to skip events"],
  ["describe deployments -A -l app=web", "Find matching deployments across all namespaces"],
  ["get co", "Check OpenShift cluster operators"],
  ["logs POD -c CONTAINER --tail=100", "Read the last 1–1,000 lines of a pod log"],
  ["use NAMESPACE", "Change the namespace for this cluster"],
  ["api-resources", "Discover resource names and shortcuts"],
  ["whoami", "Show your identity inside Kubernetes"],
  ["version", "Show the Kubernetes server version"],
  ["connect", "Show the command for full terminal access"],
  ["clear", "Clear the output"]
];

export function suggestions(line, resources) {
  const cmd = line.trimStart().replace(/^(oc|kubectl)\s+/, "");
  const words = cmd.split(/\s+/);
  const fragment = words.at(-1);
  let choices = [];
  if (words.length === 1) choices = verbs;
  if (words.length === 2 && ["get","describe"].includes(words[0])) {
    choices = resources.flatMap(r => [r.resource, r.singularResource, ...(r.shortNames || []),
      ...(fragment.includes(".") && r.group ? [r.resource + "." + r.group] : [])]);
  }
  if (words.at(-2) === "-o") choices = ["json", "wide", "yaml"];
  return [...new Set(choices.filter(x => x && x.startsWith(fragment)))].sort();
}

export function printTable({table: data, all, wide, resource}) {
  const columns = data.columnDefinitions || [];
  const visible = columns.map((col,i) => wide || !col.priority ? i : -1).filter(i => i !== -1);
  const headers = visible.map(i => columns[i].name);
  if (all) headers.unshift("Namespace");
  const rows = (data.rows || []).map(row => {
    const {name, namespace} = row.object.metadata;
    const values = visible.map(i => row.cells[i] == null ? "" : String(row.cells[i]));
    if (all) values.unshift(namespace);
    const target = resource && name && (!all || namespace) ?
      resource + "/" + name + (namespace ? " -n " + namespace : "") : "";
    return {values, command:target && "get " + target + " -o yaml", describe:target && "describe " + target};
  });
  return {headers, rows};
}

function catalog(resources) {
  const rows = resources.map(r => {
    const name = r.resource + (r.group ? "." + r.group : "");
    return {values:[name, r.shortNames?.join(", ") || "", r.version, r.scope],
      command:r.verbs.includes("list") ? "get " + name : ""};
  });
  return {headers:["Resource","Short names","Version","Scope"], rows};
}

function button(label, fn, className = "") {
  const b = el("button", className, label);
  b.type = "button";
  b.onclick = fn;
  return b;
}

function output(result, run) {
  const data = result.table ? printTable(result) : result.resources ? catalog(result.resources) : null;
  if (!data || !data.rows.length) {
    const text = result.text || (data ? "No resources found." : "No output.");
    return {node:el("pre", "", text), text};
  }
  const {headers,rows} = data;
  const name = result.resources ? 0 : headers.findIndex(label => label.toLowerCase() === "name");
  const text = [headers, ...rows.map(row => row.values)].map(row => row.join("\t")).join("\n");
  const node = table(result.resource ? [...headers,"Details"] : headers, rows.map(({values, command, describe}) => {
    const cells = values.map((value,i) => command && i === name ? button(value, () => run(command), "shell-link") : value);
    if (result.resource) cells.push(describe ? button("Describe", () => run(describe), "shell-link") : "");
    return cells;
  }));
  return {node,text};
}

export function shell(cluster) {
  const {name, uid} = cluster.metadata;
  const endpoint = cluster.status?.controlPlaneEndpoint;
  if (!uid || !endpoint?.host || cluster.metadata.deletionTimestamp) {
    return el("p","panel notice","The shell needs an active cluster with a control plane endpoint.");
  }
  const target = document.querySelector("#console").dataset;
  const key = JSON.stringify(["shell", target.endpoint, target.arn, uid]);
  let history = [], namespace = "default", draft = "", index = 0, resources = [], pending;
  try {
    const saved = JSON.parse(sessionStorage.getItem(key));
    if (Array.isArray(saved?.history)) history = saved.history;
    if (saved?.namespace) namespace = saved.namespace;
  } catch { /* Session storage may be disabled. */ }
  index = history.length;
  const connection = new AbortController();
  const access = el("section", "panel terminal-access");
  const snippet = el("pre", "", "Preparing terminal command…");
  const heading = el("div", "toolbar", el("h2", "", "Connect from your terminal"));
  access.append(heading, el("p", "", "Paste into bash or zsh to open a shell with a temporary kubeconfig. Try oc get nodes or kubectl get nodes. Type exit to return."), snippet,
    el("p", "", "Your full cluster permissions apply here. Keep the console running if you use a shared AWS profile."));
  query("connect", connection.signal).then(result => {
    snippet.textContent = result.text;
    if (result.notice) snippet.before(el("p", "warning", result.notice));
    heading.append(copyButton(() => result.text, "Copy command"));
  }).catch(error => {
    if (!connection.signal.aborted) snippet.textContent = error.message;
  });
  const view = el("section", "shell");
  view.dataset.uid = uid;
  const screen = el("div", "shell-screen");
  screen.setAttribute("role","log");
  screen.setAttribute("aria-label","Command output");
  const expand = button("Full screen", () => {
    expand.textContent = view.classList.toggle("expanded") ? "Exit full screen" : "Full screen";
    input.focus();
  });
  const title = el("div", "shell-title", el("strong", "", name), el("span", "", target.region),
    el("span", "shell-mode", "Read-only"));
  title.title = endpoint.host;
  const terminal = button("Terminal access", () => {
    if (view.classList.contains("expanded")) expand.click();
    access.scrollIntoView({block:"nearest"});
    heading.querySelector("button")?.focus({preventScroll:true});
  });
  const bar = el("div", "shell-bar", title, terminal, button("Help", () => run("help")),
    button("Clear", () => run("clear")), expand);
  const prompt = el("span", "shell-prompt", namespace + " ❯");
  const input = el("input", "");
  input.setAttribute("aria-label", "Kubernetes command");
  input.placeholder = "Enter a command, e.g. get pods -A";
  input.spellcheck = false;
  input.autocomplete = "off";
  input.autocapitalize = "none";
  input.maxLength = 1024;
  const submit = el("button", "shell-run", "Run");
  const choices = el("div", "shell-choices");
  const form = el("form", "shell-form", prompt, input, submit);
  form.onsubmit = event => {
    event.preventDefault();
    if (pending) pending.abort();
    else run(input.value);
  };
  const hints = el("div", "shell-hints", "Tab to complete · ↑ ↓ history · Ctrl+C to cancel");
  view.append(bar, screen, choices, form, hints);
  screen.append(el("div", "shell-welcome", el("strong", "", "Kubernetes shell"),
    "Run a read-only query using your current AWS identity. You can prefix commands with oc or kubectl.",
    el("div", "shell-examples", ...["get nodes", "describe nodes", "get co", "get pods -A", "whoami"].map(line =>
      button(line, () => run(line))))));
  requestAnimationFrame(() => {
    if (!view.isConnected) return;
    document.querySelector('#tabs [aria-current="page"]')?.scrollIntoView({block:"nearest", inline:"nearest"});
    input.focus({preventScroll:true});
  });

  async function query(command, signal) {
    const response = await fetch("/local/shell", {
      method:"POST", signal, redirect:"error",
      headers:{"Content-Type":"application/json","X-OpenAPI-Token":target.token},
      body:JSON.stringify({cluster:name,uid,command,namespace})
    });
    if (!response.ok) throw new Error((await response.text()).trim());
    return response.json();
  }

  function remember(line) {
    if (line && history.at(-1) !== line) history = [...history.slice(-99), line];
    index = history.length;
    draft = "";
    try { sessionStorage.setItem(key, JSON.stringify({history,namespace})); } catch { /* Optional. */ }
  }

  function busy(value) {
    pending = value ? new AbortController() : null;
    submit.textContent = pending ? "Stop" : "Run";
    input.readOnly = !!pending;
    form.setAttribute("aria-busy", String(!!pending));
  }

  async function run(line) {
    line = line.trim();
    if (!line || pending) return;
    choices.replaceChildren();
    input.value = "";
    input.focus({preventScroll:true});
    const cmd = line.replace(/^(oc|kubectl)\s+/, "");
    const entry = el("div","shell-entry");
    const header = el("div","shell-command", el("span","shell-prompt", prompt.textContent), el("code","",line));
    entry.append(header);
    if (cmd === "clear") {
      screen.replaceChildren();
      remember("");
      return;
    }
    screen.append(entry);
    if (screen.childElementCount > 30) screen.firstElementChild.remove();
    screen.scrollTop = screen.scrollHeight;
    try {
      if (cmd === "help") {
        entry.append(table(["Command","Description"],help),el("p","", "Lists show up to 500 rows. Some resources offer table output only. Treat logs and object data as sensitive."));
      } else if (/^use(\s|$)/.test(cmd)) {
        const match = /^use\s+([a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?)$/.exec(cmd);
        if (!match) throw new Error("Usage: use NAMESPACE");
        namespace = match[1];
        prompt.textContent = namespace + " ❯";
        entry.append("Using namespace " + namespace + ".");
      } else {
        busy(true);
        const status = el("span","shell-progress","Querying…");
        header.append(status);
        const result = await query(line, pending.signal).finally(() => status.remove());
        if (result.resources) resources = result.resources;
        const {node,text} = output(result,run);
        header.append(copyButton(() => text, "Copy"));
        entry.append(node);
        if (result.notice) entry.append(el("p","shell-warning",result.notice));
        if (result.more) entry.append(el("p","shell-warning","Showing the first 500 results. Narrow the query by label or namespace."));
      }
      remember(line);
    } catch (error) {
      entry.append(el("pre","shell-warning",error.name === "AbortError" ? "Cancelled." : error.message));
    } finally {
      busy(false);
      screen.scrollTop = Math.min(screen.scrollHeight, entry.offsetTop);
    }
  }

  function complete(word) {
    input.value = input.value.replace(/\S*$/, word + " ");
    choices.replaceChildren();
    input.focus();
  }

  async function suggest() {
    const line = input.value;
    if (!resources.length && completingResource.test(line.trimStart())) {
      busy(true);
      choices.textContent = "Discovering resources…";
      try {
        resources = (await query("api-resources", pending.signal)).resources || [];
      } catch (error) {
        choices.textContent = error.name === "AbortError" ? "" : error.message;
        return;
      } finally { busy(false); }
    }
    const matches = suggestions(line, resources);
    const last = line.split(/\s+/).at(-1);
    if (matches.length === 1 || matches.includes(last)) return complete(matches.includes(last) ? last : matches[0]);
    choices.replaceChildren(...matches.slice(0,14).map(word => button(word, () => complete(word))));
    if (!matches.length) choices.textContent = "No matching resource. Try api-resources.";
    if (matches.length > 14) choices.append("Type more to narrow the list.");
  }

  input.oninput = () => choices.replaceChildren();
  input.onkeydown = event => {
    if (event.ctrlKey && event.key === "c" && pending) pending.abort();
    if (pending) return;
    if (event.key === "Tab" && !event.shiftKey && !choices.textContent && input.selectionStart === input.value.length &&
        (suggestions(input.value, resources).length || (!resources.length && completingResource.test(input.value.trimStart())))) {
      event.preventDefault();
      suggest();
    }
    if (event.key === "ArrowUp" || event.key === "ArrowDown") {
      event.preventDefault();
      if (index===history.length) draft = input.value;
      index = Math.max(0, Math.min(history.length, index + (event.key==="ArrowUp" ? -1 : 1)));
      input.value = history[index] ?? draft;
      input.setSelectionRange(input.value.length,input.value.length);
      choices.replaceChildren();
    }
  };
  view.onkeydown = event => {
    if (event.key !== "Escape") return;
    if (choices.textContent) choices.replaceChildren();
    else if (view.classList.contains("expanded")) expand.click();
  };
  view.dispose = () => {
    connection.abort();
    pending?.abort();
  };
  return el("div", "shell-layout", view, access);
}
