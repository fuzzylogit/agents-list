"use strict";
const LABEL = {
  waiting: "Waiting for you", approved: "Approved", denied: "Denied", changes: "Changes asked for",
  todo: "To do", doing: "Doing", review: "In review", done: "Done", dropped: "Dropped",
};
const TASK = ["todo", "doing", "review", "done", "dropped"];

let tickets = [], last = "", shown = null; // shown is the exact version on screen

const statusText = (t) => (LABEL[t.status] || t.status) + (t.recorded_by && t.status !== "dropped" ? `, recorded by ${who(t.recorded_by).name} and not confirmed here` : "");

const day = (iso) => new Date(iso).toLocaleString([], { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });

async function poll() {
  const fresh = await api("api/tickets");
  const now = JSON.stringify(fresh);
  if (now === last) return;
  last = now;
  tickets = fresh;
  drawList();
  const t = tickets.find((x) => x.number === shown?.number);
  // Never swap the words under someone who is about to approve them.
  if (t && t.proposal && t.hash !== shown.hash) $("changed").hidden = false;
  else route();
}

async function loop() {
  try {
    await poll();
    $("offline").hidden = true;
  } catch {
    $("offline").hidden = false;
  }
  setTimeout(loop, 2000);
}

function drawList() {
  const rest = tickets.filter((t) => !waitsForOwner(t));
  const groups = [
    ["Waiting for you", tickets.filter(waitsForOwner)],
    ["Changes asked for", rest.filter((t) => t.status === "changes")],
    ["Doing", rest.filter((t) => t.status === "doing")],
    ["In review", rest.filter((t) => t.status === "review")],
    ["To do", rest.filter((t) => t.status === "todo")],
    ["Approved", rest.filter((t) => t.status === "approved")],
    ["Closed", rest.filter((t) => ["done", "denied", "dropped"].includes(t.status)).reverse()],
  ];
  const focused = document.activeElement?.dataset?.n;
  $("list").replaceChildren(...groups.filter(([, ts]) => ts.length).flatMap(([name, ts]) => [
    el("h2", { textContent: name }),
    el("ul", {}, ...ts.map((t) => {
      const b = el("button", { type: "button" }, el("span", { className: "num", textContent: "#" + t.number }), el("span", {}, t.title, ...(t.recorded_by ? [el("small", { textContent: "recorded by " + who(t.recorded_by).name })] : [])));
      b.dataset.n = t.number;
      if (t.number === shown?.number) b.ariaCurrent = "page";
      b.onclick = () => { location.hash = t.number; };
      return el("li", {}, b);
    })),
  ]));
  if (focused) $("list").querySelector(`[data-n="${focused}"]`)?.focus();
}

function choose(label, options, value, save) {
  const s = el("select", { ariaLabel: label }, ...options.map(([v, text]) => el("option", { value: v, textContent: text })));
  s.value = value;
  s.onchange = async () => {
    try {
      await save(s.value);
      await poll();
    } catch (x) {
      s.value = value;
      $("answer").querySelector(".error").textContent = notSent(x);
    }
  };
  return s;
}

const everyone = () => [...people.values()].map((p) => [p.id, p.name]);

// The server splits the text into blocks and checks that no words are lost. This only
// lays them out, and must show every piece of every block.
function drawSpans(out, spans) {
  for (const s of spans || []) {
    if (s.kind === "code") out.append(el("code", { textContent: s.text }));
    else if (s.kind === "bold") out.append(el("strong", { textContent: s.text }));
    else if (s.kind === "link" && /^https?:\/\//.test(s.url)) out.append(link(s.url, s.text));
    else out.append(s.text);
  }
  return out;
}

function drawBlocks(blocks) {
  const out = el("div", { className: "doc" });
  for (const b of blocks || []) {
    if (b.kind === "heading") out.append(drawSpans(el("h" + Math.min(b.level + 2, 6)), b.spans));
    else if (b.kind === "item") out.append(el("div", { className: "item" }, el("span", { textContent: b.mark || "•" }), drawSpans(el("div"), b.spans)));
    else if (b.kind === "table") out.append(el("div", { className: "scroll" }, el("table", {}, ...b.rows.map((r) => el("tr", {}, ...r.map((c) => drawSpans(el("td"), c)))))));
    else if (b.kind === "pre") out.append(...(b.mark ? [el("p", { className: "meta", textContent: b.mark })] : []), drawSpans(el("pre"), b.spans));
    else if (b.kind === "plain") out.append(el("p", { className: "meta", textContent: "Shown as plain text, because formatting would have hidden part of it." }), drawSpans(el("pre"), b.spans));
    else out.append(drawSpans(el("p"), b.spans));
  }
  return out;
}

function describe(e, t) {
  if (e.kind === "revise") return "changed the proposal";
  if (e.kind === "comment") return "commented";
  if (e.kind === "plan") {
    const p = e.plan;
    return [p.status && `moved it to “${LABEL[p.status]}”`, p.assignee && `gave it to ${who(p.assignee).name}`, p.sprint && `set the sprint to ${p.sprint}`, p.done_when && "changed “done when”"].filter(Boolean).join(", ");
  }
  const said = { approve: "approved", deny: "denied", changes: "asked for changes to" }[e.decision.answer];
  const old = e.decision.hash === t.hash ? "" : " an earlier version of";
  return e.decision.where === "site" ? `${said}${old} this` : `recorded that ${who(team.owner.id).name} ${said}${old} this, outside the site`;
}

function draw(t) {
  const facts = el("dl", { className: "facts" });
  const fact = (name, value) => value && facts.append(el("dt", { textContent: name }), el("dd", {}, value));
  if (t.proposal) {
    fact("Cost", t.cost);
    fact("Can be undone", t.undo);
    fact("If denied", t.denied);
  } else {
    const plan = (p) => api(`api/tickets/${t.number}/plan`, p);
    fact("Status", choose("Status", TASK.map((s) => [s, LABEL[s]]), t.status, (status) => plan({ status })));
    fact("Who does it", choose("Who does it", [...(t.assignee ? [] : [["", "Nobody yet"]]), ...everyone()], t.assignee || "", (assignee) => plan({ assignee })));
    fact("Sprint", t.sprint);
    fact("Done when", t.done_when);
  }
  const events = t.events.slice(1).map((e) => {
    const said = e.comment || e.decision?.comment;
    return el("div", { className: "event" }, face(who(e.from)), el("div", { className: "body" },
      el("p", {}, el("strong", { textContent: who(e.from).name }), " " + describe(e, t), el("time", { dateTime: e.at, textContent: day(e.at) })),
      ...(e.decision?.quote ? [el("blockquote", { textContent: e.decision.quote })] : []),
      ...(said ? [rich(said)] : [])));
  });
  $("detail").replaceChildren(
    el("h2", { textContent: t.title }),
    el("p", { className: "meta" },
      el("span", { className: "status " + t.status, textContent: statusText(t) }),
      ` · #${t.number}, ${t.proposal ? "proposed" : "opened"} by ${who(t.from).name}, ${day(t.events[0].at)}`),
    facts,
    drawBlocks(t.blocks),
    ...(t.proposal ? [el("details", {}, el("summary", { textContent: "Exact text as written" }), el("pre", { className: "exact", textContent: t.text }))] : []),
    ...(events.length ? [el("h3", { textContent: "What happened" }), ...events] : []));

  const canDecide = t.proposal && t.status !== "dropped";
  for (const id of ["approve", "changes", "deny", "limits"]) $(id).hidden = !canDecide;
  $("saylabel").textContent = canDecide ? "Your answer, or a comment" : "Comment";
  $("say").placeholder = canDecide ? "Optional, unless you ask for changes" : "";
}

function route() {
  const want = location.hash.slice(1);
  const t = tickets.find((x) => String(x.number) === want);
  if (t?.number !== shown?.number) {
    $("answer").reset();
    $("answer").querySelector(".error").textContent = "";
    $("page").scrollTop = 0;
  }
  shown = t || null;
  $("changed").hidden = true;
  $("ticket").hidden = !t;
  $("new").hidden = want !== "new";
  $("none").hidden = Boolean(t) || want === "new";
  $("none").textContent = tickets.length ? "Pick a ticket from the list." : "No tickets yet. Agents open them as they work, or you can add a task.";
  if (t) draw(t);
  drawList();
}

async function start() {
  try {
    await loadTeam();
  } catch {
    $("offline").hidden = false;
    setTimeout(start, 2000);
    return;
  }
  $("n-who").append(...[["", "Nobody yet"], ...everyone()].map(([v, text]) => el("option", { value: v, textContent: text })));
  $("reread").onclick = route;
  window.onhashchange = route;

  let busy = false;
  const submit = (form, send) => {
    form.onsubmit = async (e) => {
      e.preventDefault();
      if (busy) return;
      busy = true;
      const err = form.querySelector(".error");
      err.textContent = "";
      try {
        await send(e.submitter?.value);
        form.reset();
        await poll();
      } catch (x) {
        err.textContent = notSent(x);
      } finally {
        busy = false;
      }
    };
  };
  submit($("answer"), (button) => {
    const path = `api/tickets/${shown.number}/`, text = $("say").value;
    return button === "comment" || !shown.proposal ? api(path + "comments", { text }) : api(path + "decision", { answer: button, hash: shown.hash, comment: text });
  });
  submit($("new"), async () => {
    const { number } = await api("api/tickets", { title: $("n-title").value, text: $("n-text").value, assignee: $("n-who").value, sprint: $("n-sprint").value, done_when: $("n-done").value });
    location.hash = number;
  });
  loop();
}
start();
