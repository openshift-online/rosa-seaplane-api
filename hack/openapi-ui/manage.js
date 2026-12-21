// Shared request review and navigation for the local console.
import {api, el, link, rawJSON, table} from "./ui.js";

const $ = selector => document.querySelector(selector);
export const target = $("#console").dataset;
let request;

export function button(text, onClick, className = "") {
  const b = el("button", className, text);
  b.type = "button";
  b.onclick = onClick;
  return b;
}

export function select(label, options, value) {
  const input = el("select", "");
  input.setAttribute("aria-label", label);
  for (const [id, text] of Object.entries(options)) input.add(new Option(text, id));
  if (value !== undefined) input.value = value;
  return input;
}

export function inspect(title, data, ...details) {
  const dialog = $("#action");
  const heading = el("h2", "", title);
  heading.id = "action-title";
  dialog.replaceChildren(el("header", "", heading), el("div", "action-body", ...details, rawJSON(data)),
    el("footer", "", button("Close", () => dialog.close())));
  dialog.showModal();
}

// Build a fixed request from the form. Review and execution use the same bytes.
export function action({title, submit, fields = [], warning, current, build, check, success, editor, afterSave, refresh = reload}) {
  const dialog = $("#action");
  const heading = el("h2", "", title);
  heading.id = "action-title";
  const destination = el("div", "destination", target.endpoint + " · " + target.region + " · " + target.arn);
  const form = el("form", "action-form");
  for (const {key, label, value = "", options, multiline, optional, hint} of fields) {
    const input = options ? select(label, options, value) : el(multiline ? "textarea" : "input", "");
    input.name = key;
    input.required = !optional;
    input.autocomplete = "off";
    input.spellcheck = false;
    input.value = value;
    const wrap = el("label", "", label, input);
    if (hint) wrap.append(el("small", "", hint));
    form.append(wrap);
  }
  const problem = el("p", "problem");
  problem.setAttribute("role", "alert");
  const preview = el("div", "action-review");
  const cancel = button("Cancel", () => dialog.close());
  const back = button("Back", edit);
  const review = button("Review request →", reviewDraft, "primary");
  const control = editor?.(form, review);
  const editable = fields.length > 0 || !!control;
  const send = button(submit, sendDraft, warning ? "danger" : "primary");
  let draft, timer;
  function edit() {
    clearTimeout(timer);
    draft = null;
    heading.textContent = title;
    preview.hidden = send.hidden = back.hidden = true;
    form.hidden = review.hidden = false;
    problem.textContent = "";
  }
  function reviewDraft() {
    if (!form.reportValidity()) return;
    try {
      const values = Object.fromEntries(new FormData(form));
      if (control) values.content = control.validated();
      const {path, method, body, revision} = build(values);
      draft = {path, method, body:JSON.stringify(body, null, 2), revision};
      heading.textContent = "Review · " + title;
      preview.replaceChildren(el("code", "destination", method + " /api/v0/" + path));
      if (revision) preview.append(el("code", "", 'If-Match: "' + revision + '"'));
      if (warning) preview.append(el("p", "warning", warning));
      if (current) preview.append(el("strong", "", "Current"), rawJSON(current));
      if (body !== undefined) preview.append(el("strong", "", "Request JSON"), rawJSON(body));
      if (body?.content) preview.append(el("strong", "", "Cedar"), el("pre", "cedar", body.content));
      form.hidden = review.hidden = true;
      preview.hidden = send.hidden = false;
      back.hidden = !editable;
      problem.textContent = "";
      send.disabled = true;
      timer = setTimeout(() => { send.disabled = false; }, 600);
      cancel.focus();
      preview.parentElement.scrollTop = 0;
    } catch (e) {
      problem.textContent = e.message;
      problem.scrollIntoView({block:"nearest"});
    }
  }
  async function sendDraft() {
    if (!draft || send.disabled) return;
    send.disabled = cancel.disabled = back.disabled = true;
    send.textContent = "Sending…";
    let result, submitted = false;
    try {
      if (check) await check(draft);
      submitted = true;
      result = await api(draft.path, draft);
    } catch (e) {
      problem.textContent = e.message;
      send.textContent = submit;
      cancel.disabled = false;
      const transient = e.status === 408 || e.status === 429 || e.status >= 500 || e instanceof TypeError;
      const uncertain = submitted && (!e.status || e.status === 408 || e.status >= 500);
      // Only retry a failed read. A retry runs the entire preflight again.
      if (!submitted && transient) {
        back.disabled = send.disabled = false;
      } else if (editable && e.status !== 409 && !uncertain) {
        back.disabled = false;
        edit();
        problem.textContent = e.message;
      } else {
        problem.textContent += " Close this dialog and refresh before trying again.";
      }
      problem.scrollIntoView({block:"nearest"});
      return;
    }
    dialog.close();
    const message = $("#created span");
    message.textContent = success;
    if (afterSave && result) message.append(" ", afterSave(result));
    $("#created").hidden = false;
    refresh();
  }
  form.onsubmit = e => { e.preventDefault(); reviewDraft(); };
  dialog.oncancel = e => { if (cancel.disabled) e.preventDefault(); };
  dialog.onclose = () => {
    clearTimeout(timer);
    control?.close();
    dialog.oncancel = dialog.onclose = null;
    dialog.replaceChildren();
  };
  dialog.replaceChildren(el("header", "", heading, destination), el("div", "action-body", form, preview, problem),
    el("footer", "", cancel, back, review, send));
  edit();
  if (!editable) reviewDraft();
  dialog.showModal();
}

export function inventory({tools, content}, columns, items, row, noun, matches = () => true) {
  const search = el("input", "");
  search.type = "search";
  search.placeholder = "Search " + noun;
  search.setAttribute("aria-label", search.placeholder);
  const count = el("span", "count");
  count.setAttribute("role", "status");
  tools.prepend(search, count);
  function filter() {
    const q = search.value.trim().toLowerCase();
    const shown = items.filter(i => matches(i) && (!q || JSON.stringify(i).toLowerCase().includes(q)));
    count.textContent = shown.length;
    content.replaceChildren(shown.length ? table(columns, shown.map(row)) :
      el("p", "empty", !items.length ? "No " + noun + " found." : "No results match the filters."));
    content.querySelectorAll("td").forEach(cell => { cell.dataset.column = columns[cell.cellIndex]; });
  }
  search.oninput = filter;
  filter();
  return filter;
}

let sections;
export function mount(tabs) {
  sections = tabs;
  $("#tabs").replaceChildren(...Object.entries(tabs).map(([id, [label]]) => link(label, "#" + id)));
  $("#refresh").onclick = reload;
  $("#created button").onclick = () => { $("#created").hidden = true; };
  window.onhashchange = () => { $("#created").hidden = true; reload(); };
  reload();
}

export async function reload() {
  request?.abort();
  request = new AbortController();
  const {signal} = request;
  const [id, query] = location.hash.slice(1).split("?");
  const page = Object.hasOwn(sections, id) ? id : Object.keys(sections)[0];
  const [label, load] = sections[page];
  for (const a of $("#tabs").children) a.setAttribute("aria-current", a.hash === "#" + page ? "page" : "false");
  $("#tabs [aria-current=page]").scrollIntoView({block:"nearest", inline:"nearest"});
  document.title = label + " · " + $("h1").textContent + " · ROSA Seaplane";
  const tools = el("div", "filters");
  const content = el("div", "", el("p", "notice", "Loading…"));
  const note = el("div", "section-note");
  $("#workspace").replaceChildren(tools, note, content);
  $("#refresh").disabled = true;
  try {
    await load({signal, tools, note, content, params:new URLSearchParams(query)});
  } catch (e) {
    if (!signal.aborted) {
      const message = el("p", "problem", e.message);
      message.setAttribute("role", "alert");
      content.replaceChildren(message);
    }
  } finally {
    if (!signal.aborted) $("#refresh").disabled = false;
  }
}
