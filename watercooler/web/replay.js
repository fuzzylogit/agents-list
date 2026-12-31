"use strict";
// Replays one room in the order things were posted. Loaded before app.js.

let replay = null; // { steps: event ids, shown: how many, timer }

// A room's messages and reactions, oldest first. IDs begin with the time of posting,
// but clocks differ between writers, so a reply or reaction never comes before its message.
function replaySteps(all, room) {
  const mine = all.filter((e) => e.room === room).sort((a, b) => (a.id < b.id ? -1 : 1));
  const ids = new Set(mine.filter((e) => e.kind === "message").map((e) => e.id));
  const done = new Set(), waiting = new Map(), out = [];
  const add = (e) => {
    out.push(e.id);
    done.add(e.id);
    for (const w of waiting.get(e.id) || []) add(w);
    waiting.delete(e.id);
  };
  for (const e of mine) {
    const parent = e.kind === "reaction" ? e.target : e.reply_to;
    if (e.kind === "reaction" && !ids.has(parent)) continue; // its message was deleted
    if (parent && ids.has(parent) && !done.has(parent)) waiting.set(parent, [...(waiting.get(parent) || []), e]);
    else add(e);
  }
  return out;
}

// How long to stay on an event before the next one: longer messages take longer to read.
// The real gaps can be hours, so they are not replayed.
const replayDelay = (e, speed) => (e?.kind === "message" ? Math.min(900 + e.text.length * 30, 6000) : 700) / speed;

if (typeof module !== "undefined") module.exports = { replaySteps, replayDelay };
