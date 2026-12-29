import {category, fromStatement, recipes, selection, statement} from "./cedar.js";
import {button, select, target} from "./manage.js";
import {collection, el} from "./ui.js";

async function local(path, signal, body) {
  const response = await fetch("/local/cedar/" + path, {
    method:body === undefined ? "GET" : "POST", headers:{"X-OpenAPI-Token":target.token},
    signal, body, redirect:"error"
  });
  if (!response.ok) throw new Error((await response.text()).trim());
  return response;
}

function input(name, placeholder = name) {
  const field = el("input", "");
  field.setAttribute("aria-label", name);
  field.placeholder = placeholder;
  return field;
}

function toggle(label) {
  const check = el("input", "");
  check.type = "checkbox";
  return {check, row:el("label", "toggle", check, label)};
}

function actionPicker($, catalog, change) {
  const selected = new Set();
  const search = $("input[type=search]");
  const list = $("#action-list");
  const groups = new Map(), checks = new Map();
  for (const [id, action] of Object.entries(catalog)) {
    const group = category(id, action);
    if (!groups.has(group)) groups.set(group,el("section", "", el("strong", "", group)));
    const {check, row} = toggle(id);
    check.onchange = () => {
      if (check.checked) selected.add(id);
      else selected.delete(id);
      display();
      change();
    };
    groups.get(group).append(row);
    checks.set(id,check);
  }
  const order = ["Action groups","Clusters","Node pools","OIDC configs","DNS reservations","Access labels","Account","Access management"];
  for (const name of order) if (groups.has(name)) list.append(groups.get(name));
  const empty = el("small", "", "No matching actions.");
  list.append(empty);
  search.oninput = () => {
    const query = search.value.toLowerCase().trim();
    for (const [name,section] of groups) {
      for (const row of section.querySelectorAll("label")) row.hidden = !(name+" "+row.textContent).toLowerCase().includes(query);
      section.hidden = !section.querySelector("label:not([hidden])");
    }
    empty.hidden = !!list.querySelector("section:not([hidden])");
    list.scrollTop = 0;
  };
  function display() {
    $(".count").textContent = selected.size + " selected";
    const chips = [...selected].map(id => {
      const chip = button(id + " ×", () => checks.get(id).click());
      chip.setAttribute("aria-label","Remove " + id);
      return chip;
    });
    $("#picked").replaceChildren(...chips);
  }
  return {
    read:() => [...selected],
    set(ids) {
      selected.clear();
      for (const id of ids) selected.add(id);
      for (const [id,check] of checks) check.checked = selected.has(id);
      search.value = "";
      search.oninput();
      display();
    }
  };
}

function conditions($, signal, change) {
  const cluster = input("Cluster UID","Enter UID or select a cluster");
  const region = input("Region", "us-east-1");
  const key = input("Resource label key","Key"), value = input("Resource label value","Value");
  const requested = input("Requested label key","Key"), requestedValue = input("Requested label value","Value");
  const days = select("Days", {weekdays:"Mon–Fri",all:"Every day"});
  const hours = start => Object.fromEntries(Array.from({length:24},(_,i) => [i+start,(i+start)+":00"]));
  const start = select("Start hour UTC",hours(0)), end = select("End hour UTC",hours(1));
  const switches = {};
  let loaded = false;
  async function loadClusters() {
    if (loaded) return;
    loaded = true;
    const hint = el("small", "", "Loading clusters…");
    const choices = el("datalist", "");
    choices.id = "policy-clusters";
    cluster.setAttribute("list", choices.id);
    cluster.parentElement.append(choices,hint);
    try {
      const clusters = await collection("clusters",signal);
      for (const {metadata} of clusters) {
        if (!metadata.deletionTimestamp && metadata.uid) choices.append(new Option(metadata.name,metadata.uid));
      }
      hint.textContent = "The statement uses the cluster UID in " + target.region + ".";
    } catch { hint.textContent = "Cluster list unavailable. Enter the cluster UID directly."; }
  }
  function add(id, title, ...fields) {
    const {check, row} = toggle(title);
    const controls = el("div", "condition-fields", ...fields);
    switches[id] = {check,row,controls};
    $("#conditions").append(row,controls);
    check.onchange = () => {
      controls.hidden = !check.checked;
      if (check.checked && id === "cluster") loadClusters();
      change();
    };
    controls.oninput = change;
  }
  add("label","Resource label equals",key,value);
  add("requested","Requested label equals",requested,requestedValue);
  add("cluster","Specific cluster or its node pools",cluster);
  cluster.onfocus = loadClusters;
  add("region","Region equals",region);
  add("hours","Time window (UTC)",days,start,el("span","","to"),end);
  return {
    set(spec) {
      [key.value,value.value] = spec.label || ["",""];
      [requested.value,requestedValue.value] = spec.requested || ["",""];
      region.value = spec.region ?? target.region;
      cluster.value = spec.cluster || "";
      days.value = spec.hours?.weekdays === false ? "all" : "weekdays";
      start.value = spec.hours?.start ?? 9;
      end.value = spec.hours?.end ?? 17;
      for (const [id,{check,controls}] of Object.entries(switches)) {
        check.checked = spec[id] !== undefined;
        controls.hidden = !check.checked;
      }
    },
    read(can) {
      for (const [id,{check,row,controls}] of Object.entries(switches)) {
        check.disabled = !check.checked && can[id] === false;
        row.title = check.disabled ? "Incompatible with the selected actions" : "";
        controls.hidden = !check.checked;
      }
      const result = {};
      if (switches.label.check.checked) result.label = [key.value,value.value];
      if (switches.requested.check.checked) result.requested = [requested.value,requestedValue.value];
      if (switches.cluster.check.checked) result.cluster = cluster.value;
      if (switches.region.check.checked) result.region = region.value;
      if (switches.hours.check.checked) result.hours = {weekdays:days.value === "weekdays", start:+start.value, end:+end.value};
      return result;
    }
  };
}

export function policyBuilder(form, review, saved = "") {
  const controller = new AbortController();
  const {signal} = controller;
  form.append(document.querySelector("#policy-editor").content.cloneNode(true));
  const $ = selector => form.querySelector(selector);
  const text = $("textarea"), status = $("#validation"), controls = $(".policy-controls");
  const recipe = $("#recipe"), effect = $("#effect"), note = $("#draft-note");
  const builder = $('[data-mode="builder"]'), cedar = $('[data-mode="cedar"]');
  const summary = $("#policy-summary"), hints = $("#policy-hints");
  let picker, filters, catalog, manual, generated, valid, timer, version = 0;
  function result(message, state) {
    status.textContent = message;
    status.className = state;
    review.disabled = state !== "valid";
  }
  function validate(problem) {
    clearTimeout(timer);
    valid = undefined;
    const request = ++version;
    const content = text.value;
    if (problem || !content.trim()) {
      result(problem || "Enter one Cedar statement.", "pending");
      return;
    }
    result("Checking against the local Seaplane schema…","pending");
    timer = setTimeout(async () => {
      try {
        await local("validate",signal,content);
        if (request !== version) return;
        valid = content;
        result("✓ Valid against the local Seaplane schema", "valid");
      } catch (e) {
        if (request === version && !signal.aborted) result(e.message,"problem");
      }
    },220);
  }
  function render() {
    const actions = picker.read();
    const {can,members} = selection(catalog,actions);
    const spec = {effect:effect.value,actions,...filters.read(can)};
    generated = "";
    hints.replaceChildren();
    summary.textContent = "";
    let problem;
    try {
      const draft = statement(catalog,spec,target);
      generated = draft.content;
      summary.textContent = draft.summary;
      if (actions.some(id => !catalog[id].resources)) {
        hints.append(el("details","",el("summary","",members.length + " actions covered"),el("small","",members.join(", "))));
      }
      for (const message of draft.warnings) hints.append(el("p","warning",message));
    } catch (e) { problem = e.message; }
    text.value = generated;
    note.hidden = manual === undefined || manual === generated;
    note.textContent = "Your separate Cedar draft is preserved. Review uses this preview.";
    validate(problem);
  }
  function setSpec(spec) {
    effect.value = spec.effect || "permit";
    picker.set(spec.actions);
    filters.set(spec);
  }
  function mode(build) {
    builder.setAttribute("aria-pressed",String(build));
    cedar.setAttribute("aria-pressed",String(!build));
    controls.disabled = controls.hidden = !build;
    text.readOnly = build;
    $("#statement-title").textContent = build ? "Cedar preview" : "Cedar statement";
    if (build) {
      render();
    } else {
      summary.textContent = "";
      hints.replaceChildren();
      text.value = manual ?? generated ?? "";
      note.hidden = manual === undefined || !generated || manual === generated;
      note.replaceChildren("Your manual draft is active. ",button("Replace with builder preview", () => {
        manual = undefined;
        mode(false);
      }));
      validate();
    }
  }
  builder.onclick = () => mode(true);
  cedar.onclick = () => mode(false);
  text.oninput = () => {
    manual = text.value;
    validate();
  };
  $("#copy-cedar").onclick = async e => {
    const b = e.currentTarget;
    try { await navigator.clipboard.writeText(text.value); b.textContent = "Copied"; }
    catch { text.select(); b.textContent = "Select and copy"; }
    setTimeout(() => { b.textContent = "Copy Cedar"; },1600);
  };
  function change() { recipe.value = ""; render(); }
  builder.disabled = cedar.disabled = true;
  text.readOnly = true;
  controls.hidden = true;
  result("Loading the local Seaplane schema…","pending");
  local("actions",signal).then(response => response.json()).then(data => {
    if (signal.aborted) return;
    catalog = data;
    picker = actionPicker($,catalog,change);
    filters = conditions($,signal,change);
    for (const [name,spec] of Object.entries(recipes)) {
      if (spec.actions.every(id => Object.hasOwn(catalog,id))) recipe.add(new Option(name,name));
    }
    recipe.onchange = () => {
      setSpec(recipes[recipe.value] || {actions:[]});
      render();
    };
    effect.onchange = change;
    const spec = fromStatement(catalog,saved,target);
    setSpec(spec || {actions:[]});
    if (saved && !spec) manual = saved;
    builder.disabled = cedar.disabled = false;
    mode(!saved || !!spec);
  }).catch(e => { if (!signal.aborted) result(e.message,"problem"); });
  return {
    validated() {
      if (valid === undefined || valid !== text.value) throw new Error("Wait for a valid Cedar statement before reviewing.");
      return valid;
    },
    close() { clearTimeout(timer); controller.abort(); }
  };
}
