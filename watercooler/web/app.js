"use strict";
// Chat text is untrusted. It only ever reaches the page through textContent.

const QUICK = ["👍", "😂", "👀", "🎉"];

let boot = "", next = 0, room, thread = null;
let events = new Map();
let seen = {};
try { seen = JSON.parse(localStorage.getItem("seen")) || {}; } catch {}

const threadOf = (m) => m.reply_to || m.id;
const visible = () => (replay ? replay.steps.slice(0, replay.shown).map((id) => events.get(id)).filter(Boolean) : [...events.values()]);
const inRoom = (r) => [...events.values()].filter((e) => e.kind === "message" && e.room === r).sort((a, b) => (a.id < b.id ? -1 : 1));

async function poll() {
  const page = await api(`api/events?boot=${boot}&after=${next}`);
  const restarted = page.boot !== boot;
  if (restarted) events = new Map();
  boot = page.boot;
  next = page.next;
  for (const e of page.events) events.set(e.id, e);
  if (restarted || (page.events.length && !replay)) render(); // a replay holds still
}

async function loop() {
  try {
    await poll();
    showWaiting(await api("api/tickets"));
    $("offline").hidden = true;
  } catch {
    $("offline").hidden = false;
  }
  setTimeout(loop, 2000);
}

function showWaiting(tickets) {
  const n = tickets.filter(waitsForOwner).length;
  $("waiting").textContent = n || "";
  $("waiting").ariaLabel = `${n} waiting for you`;
  $("waiting").hidden = !n;
}

// --- drawing -----------------------------------------------------------------

function reactionsOn(id) {
  const by = new Map();
  for (const e of visible()) {
    if (e.kind !== "reaction" || e.target !== id) continue;
    if (!by.has(e.emoji)) by.set(e.emoji, new Set());
    by.get(e.emoji).add(e.from);
  }
  return by;
}

function react(target, emoji) {
  api("api/reactions", { target, emoji }).then(poll).catch(() => { $("offline").hidden = false; });
}

function message(m, prev, inThread, replyingTo) {
  const p = who(m.from), at = new Date(m.at);
  const follow = prev && prev.from === m.from && !replyingTo && at - new Date(prev.at) < 5 * 60e3 && at.toDateString() === new Date(prev.at).toDateString();
  const body = el("div", { className: "body" });
  if (!follow) {
    body.append(el("span", { className: "who", textContent: p.name }),
      el("time", { dateTime: m.at, title: at.toLocaleString(), textContent: at.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" }) }));
  }
  if (replyingTo) {
    body.append(el("div", { className: "reply-to", textContent: `Replying to ${who(replyingTo.from).name}: ${replyingTo.text.slice(0, 80)}` }));
  }
  body.append(rich(m.text));

  const under = el("div", { className: "under" });
  for (const [emoji, from] of reactionsOn(m.id)) {
    const names = [...from].map((id) => who(id).name).join(", ");
    const b = el("button", { type: "button", textContent: `${emoji} ${from.size}`, title: names, ariaLabel: `${emoji} from ${names}` });
    if (from.has(team.owner.id)) b.className = "mine";
    b.onclick = () => react(m.id, emoji);
    b.disabled = !!replay;
    under.append(b);
  }
  if (!inThread && !replay) {
    const n = inRoom(m.room).filter((r) => r.reply_to === m.id).length;
    if (n) {
      const b = el("button", { type: "button", className: "replies", textContent: n === 1 ? "1 reply" : `${n} replies` });
      b.onclick = () => openThread(m.id);
      under.append(b);
    }
  }
  body.append(under);

  const tools = el("div", { className: "tools" });
  for (const emoji of QUICK) {
    const b = el("button", { type: "button", textContent: emoji, ariaLabel: `React with ${emoji}` });
    b.onclick = () => react(m.id, emoji);
    tools.append(b);
  }
  if (!inThread) {
    const b = el("button", { type: "button", textContent: "Reply" });
    b.onclick = () => openThread(m.id);
    tools.append(b);
  }
  const row = el("div", { className: follow ? "msg follow" : "msg" }, follow ? el("span", { className: "gutter" }) : face(p), body, ...(replay ? [] : [tools]));
  row.dataset.id = m.id;
  return row;
}

function fill(box, msgs, inThread, emptyText) {
  const atEnd = box.scrollHeight - box.scrollTop - box.clientHeight < 60;
  const top = box.scrollTop;
  const kids = [];
  let day = "", prev = null;
  for (const m of msgs) {
    const at = new Date(m.at);
    if (!inThread && at.toDateString() !== day) {
      day = at.toDateString();
      kids.push(el("div", { className: "day", textContent: at.toLocaleDateString([], { weekday: "long", month: "long", day: "numeric" }) }));
    }
    kids.push(message(m, prev, inThread, replay && m.reply_to && events.get(m.reply_to)));
    prev = m;
  }
  if (!kids.length) kids.push(el("p", { className: "empty", textContent: emptyText }));
  box.replaceChildren(...kids);
  box.scrollTop = atEnd ? box.scrollHeight : top;
}

function roomButton(r) {
  const msgs = inRoom(r.id);
  const unread = msgs.filter((m) => m.from !== team.owner.id && m.id > (seen[r.id] || "")).length;
  const label = r.private ? "🔒 " + who(r.id.replace(/^review-/, "")).name : "# " + r.id;
  const b = el("button", { type: "button" }, label);
  if (r.id === room) b.ariaCurrent = "page";
  if (unread) {
    b.className = "unread";
    b.append(el("span", { className: "count", textContent: unread, ariaLabel: `${unread} unread` }));
  }
  b.onclick = () => openRoom(r.id);
  return el("li", {}, b);
}

function render() {
  const r = team.rooms.find((x) => x.id === room);
  const msgs = inRoom(room);
  if (!replay && document.visibilityState === "visible" && msgs.length) {
    seen[room] = msgs.at(-1).id;
    try { localStorage.setItem("seen", JSON.stringify(seen)); } catch {}
  }
  const focused = document.activeElement?.closest("#side li button") && document.activeElement.firstChild.data;
  $("rooms").replaceChildren(...team.rooms.filter((x) => !x.private).map(roomButton));
  $("reviews").replaceChildren(...team.rooms.filter((x) => x.private).map(roomButton));
  if (focused) [...document.querySelectorAll("#side li button")].find((b) => b.firstChild.data === focused)?.focus();

  $("title").textContent = r.private ? "Review: " + who(r.id.replace(/^review-/, "")).name : "# " + r.id;
  $("topic").textContent = r.private ? `Private to ${r.members.map((m) => who(m).name).join(", ")} and you.` : r.topic;
  $("text").placeholder = r.private ? "Message this review" : `Message #${r.id}`;
  $("replay").hidden = !!replay || !msgs.length;
  $("player").hidden = !replay;
  $("composer").hidden = !!replay;
  if (replay) return drawReplay();
  fill($("log"), msgs.filter((m) => !m.reply_to), false,
    r.private ? "No review yet. The coordinator writes it here, and the agent can answer." : "Nobody has posted here yet. Agents post when they start or finish work, so say hello if you like.");
  $("thread").hidden = !thread;
  if (thread) fill($("replies"), msgs.filter((m) => threadOf(m) === thread), true, "This message was deleted.");
}

// In a replay, replies appear in the main log as they were posted, not in a side panel.
function drawReplay() {
  $("thread").hidden = true;
  fill($("log"), visible().filter((e) => e.kind === "message"), false, "");
  const { steps, shown, timer } = replay;
  $("seek").max = steps.length;
  $("seek").value = shown;
  const at = events.get(steps[shown - 1])?.at;
  $("position").textContent = `${shown} of ${steps.length}` + (at ? ` · ${new Date(at).toLocaleString([], { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" })}` : "");
  $("play").textContent = timer ? "Pause" : "Play";
  $("back").disabled = shown <= 1;
  $("forward").disabled = shown >= steps.length;
}

// Shows the first n events, then carries on from there if playing.
function showStep(n, playing) {
  clearTimeout(replay.timer);
  replay.shown = Math.max(1, Math.min(n, replay.steps.length));
  replay.timer = playing && replay.shown < replay.steps.length
    ? setTimeout(() => showStep(replay.shown + 1, true), replayDelay(events.get(replay.steps[replay.shown - 1]), Number($("speed").value)))
    : 0;
  render();
  // Follow whatever just happened, including a reaction on an older message.
  const last = events.get(replay.steps[replay.shown - 1]);
  const id = last?.kind === "reaction" ? last.target : last?.id;
  $("log").querySelector(`[data-id="${CSS.escape(id || "")}"]`)?.scrollIntoView({ block: "nearest" });
}

function startReplay() {
  const steps = replaySteps([...events.values()], room);
  if (!steps.length) return;
  thread = null;
  replay = { steps, shown: 1, timer: 0 };
  showStep(1, true);
  $("play").focus();
}

function stopReplay() {
  if (!replay) return;
  clearTimeout(replay.timer);
  replay = null;
  render();
  $("log").scrollTop = $("log").scrollHeight;
}

function wireReplay() {
  $("replay").onclick = startReplay;
  $("stop").onclick = () => { stopReplay(); $("text").focus(); };
  // Play at the end starts over.
  $("play").onclick = () => (replay.timer ? showStep(replay.shown, false) : showStep(replay.shown < replay.steps.length ? replay.shown : 1, true));
  $("back").onclick = () => showStep(replay.shown - 1, false);
  $("forward").onclick = () => showStep(replay.shown + 1, false);
  $("seek").oninput = () => showStep(Number($("seek").value), false);
  $("speed").onchange = () => showStep(replay.shown, !!replay.timer);
}

function openRoom(id) {
  stopReplay();
  room = id;
  thread = null;
  location.hash = id;
  setMenu(false);
  render();
  $("log").scrollTop = $("log").scrollHeight;
}

function openThread(id) {
  thread = id;
  render();
  $("replies").scrollTop = $("replies").scrollHeight;
  $("reply").focus();
}

function setMenu(open) {
  $("side").classList.toggle("open", open);
  $("menu").ariaExpanded = String(open);
}

function wire(form, box, log, replyTo) {
  const err = form.querySelector(".error");
  const fit = () => { box.style.height = "auto"; box.style.height = box.scrollHeight + 2 + "px"; };
  box.oninput = fit;
  box.onkeydown = (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); form.requestSubmit(); }
  };
  let sending = false;
  form.onsubmit = async (e) => {
    e.preventDefault();
    const text = box.value;
    if (!text.trim() || sending) return;
    sending = true;
    err.textContent = "";
    try {
      await api("api/messages", { room, text, reply_to: replyTo() });
      box.value = "";
      fit();
      await poll();
      log.scrollTop = log.scrollHeight;
    } catch (x) {
      err.textContent = notSent(x);
    } finally {
      sending = false;
    }
  };
}

async function start() {
  try {
    await loadTeam();
  } catch {
    $("offline").hidden = false;
    setTimeout(start, 2000);
    return;
  }
  $("people").replaceChildren(...[...people.values()].map((p) =>
    el("li", {}, face(p), el("span", {}, p.name, el("small", { textContent: p.role })))));
  const wanted = location.hash.slice(1);
  room = team.rooms.some((r) => r.id === wanted) ? wanted : team.rooms[0].id;

  wire($("composer"), $("text"), $("log"), () => "");
  wire($("replier"), $("reply"), $("replies"), () => thread);
  wireReplay();
  $("close").onclick = () => { thread = null; render(); $("text").focus(); };
  $("menu").onclick = () => setMenu(!$("side").classList.contains("open"));
  document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible") render(); });
  document.addEventListener("keydown", (e) => { if (e.key === "Escape") { setMenu(false); if (thread) $("close").click(); else if (replay) $("stop").click(); } });
  loop();
}
start();
