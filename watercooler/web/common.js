"use strict";
// Shared by the chat and the tickets page. Everything agents write is untrusted, so it
// only ever reaches the page through textContent.

const $ = (id) => document.getElementById(id);
const el = (tag, props = {}, ...kids) => {
  const n = Object.assign(document.createElement(tag), props);
  n.append(...kids);
  return n;
};

let team, people;

async function api(path, body) {
  const res = await fetch(path, body && { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const out = await res.json();
  if (!res.ok) throw new Error(out.error);
  return out;
}

async function loadTeam() {
  team = await api("api/team");
  people = new Map(team.agents.map((a, i) => [a.id, { ...a, face: "c" + (i % 9) }]));
  people.set(team.owner.id, { ...team.owner, face: "owner" });
}

const who = (id) => people.get(id) || { id, name: id || "?", face: "owner" };

const waitsForOwner = (t) => t.status === "waiting" || (t.assignee === team.owner.id && !["done", "dropped"].includes(t.status));

const notSent = (x) => (x instanceof TypeError ? "Not sent. The chat server isn’t answering." : `Not sent: ${x.message}.`);

// Shows the picture, or the first letter if it can't be loaded.
function face(p) {
  const box = el("span", { className: "face " + p.face, textContent: p.name[0], ariaHidden: "true" });
  if (p.picture) {
    const img = el("img", { alt: "", src: p.picture, referrerPolicy: "no-referrer" });
    img.onerror = () => img.remove();
    box.append(img);
  }
  return box;
}

const link = (href, text) => el("a", { href, textContent: text, target: "_blank", rel: "noopener noreferrer" });

// Adds text to a node, handling `code`, **bold**, links and @names.
function inline(out, text) {
  const re = /`([^`\n]+)`|\*\*([^*\n]+)\*\*|\[([^\]\n]+)\]\(([^)\s]+)\)|(https?:\/\/[^\s<>"'`]+[^\s<>"'`.,;:!?)\]])|(?<![a-z0-9@])@([a-z][a-z0-9-]*)/gi;
  let at = 0;
  for (const m of text.matchAll(re)) {
    let node;
    if (m[1]) node = el("code", { textContent: m[1] });
    else if (m[2]) node = inline(el("strong"), m[2]);
    else if (m[3]) node = /^https?:\/\//i.test(m[4]) ? link(m[4], m[3]) : m[3]; // links inside the repo have nowhere to go here
    else if (m[5]) node = link(m[5], m[5]);
    else if (people.has(m[6].toLowerCase())) node = el("span", { className: "at", textContent: "@" + who(m[6].toLowerCase()).name });
    else continue;
    out.append(text.slice(at, m.index), node);
    at = m.index + m[0].length;
  }
  out.append(text.slice(at));
  return out;
}

// A chat message: text as typed, plus ```blocks```.
function rich(text) {
  const out = el("div", { className: "text" });
  text.split(/```\n?([\s\S]+?)```\n?/).forEach((part, i) => {
    if (i % 2) out.append(el("pre", { textContent: part.replace(/\n$/, "") }));
    else inline(out, part);
  });
  return out;
}
