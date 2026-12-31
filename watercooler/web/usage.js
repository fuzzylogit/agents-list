"use strict";
const compact = new Intl.NumberFormat(undefined, { notation: "compact", maximumSignificantDigits: 3 });
const whole = new Intl.NumberFormat();
const dollars = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });

const MEASURES = {
  new: { name: "New tokens", of: (r) => r.input_tokens + r.cache_write_tokens + r.output_tokens, short: (v) => compact.format(v), full: (v) => whole.format(v) },
  cache: { name: "Tokens re-read from cache", of: (r) => r.cache_read_tokens, short: (v) => compact.format(v), full: (v) => whole.format(v) },
  cost: { name: "Estimated cost", of: (r) => r.cost_usd, short: (v) => dollars.format(v), full: (v) => dollars.format(v) },
};
const HOUR = 3600e3;

let rows, names;

const sum = (rs, m) => rs.reduce((n, r) => n + m.of(r), 0);
const when = (d) => d.toLocaleString([], { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });

function svg(tag, attrs, text) {
  const n = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
  if (text !== undefined) n.textContent = text;
  return n;
}

// Running totals. Entries nobody recorded counts for add nothing and get no dot.
function series(rs, m) {
  let total = 0;
  return rs.filter((r) => r.known).map((r) => ({ row: r, at: new Date(r.at), total: (total += m.of(r)) }));
}

function niceMax(v) {
  const p = 10 ** Math.floor(Math.log10(v || 1));
  return [1, 2, 2.5, 5, 10].find((k) => k * p >= v) * p;
}

// The same time range everywhere, so the small charts line up with the big one.
function timeRange() {
  const at = rows.map((r) => +new Date(r.at));
  const lo = Math.min(...at), hi = Math.max(...at);
  const pad = Math.max((hi - lo) * 0.04, HOUR / 2);
  return [lo - pad, hi + pad];
}

function timeTicks([lo, hi]) {
  const step = [1, 3, 6, 12, 24, 48, 168, 336, 720].find((h) => (hi - lo) / (h * HOUR) <= 7) || 2160;
  const d = new Date(lo);
  d.setHours(0, 0, 0, 0);
  const out = [];
  for (; d <= hi; step < 24 ? d.setHours(d.getHours() + step) : d.setDate(d.getDate() + step / 24)) {
    if (+d >= lo) out.push([+d, d.getHours() ? d.toLocaleTimeString([], { hour: "numeric" }) : d.toLocaleDateString([], { month: "short", day: "numeric" })]);
  }
  return out;
}

function steps(points, x, y, left) {
  let d = `M${left},${y(0)}`;
  for (const p of points) d += `H${x(p.at)}V${y(p.total)}`;
  return d;
}

function bigChart(points, m, person) {
  const box = $("chart");
  box.replaceChildren();
  if (!points.length) {
    box.append(el("p", { className: "none", textContent: "Nothing logged yet." }));
    return;
  }
  const W = Math.max(box.clientWidth, 280), H = 320, L = 52, R = 14, T = 24, B = 28;
  const range = timeRange(), top = niceMax(points.at(-1).total);
  const x = (t) => L + ((t - range[0]) / (range[1] - range[0])) * (W - L - R);
  const y = (v) => H - B - (v / top) * (H - T - B);
  const total = m.full(points.at(-1).total);
  const g = svg("svg", { viewBox: `0 0 ${W} ${H}`, height: H, tabindex: 0, role: "img", "aria-label": `${m.name} over time for ${person}. ${total} recorded in all. Use the arrow keys to step through the entries.` });
  for (let i = 0; i <= 4; i++) {
    const v = (top * i) / 4;
    g.append(svg("line", { class: "grid", x1: L, x2: W - R, y1: y(v), y2: y(v) }), svg("text", { class: "tick", x: L - 8, y: y(v) + 4, "text-anchor": "end" }, m.short(v)));
  }
  let last = -Infinity;
  for (const [t, label] of timeTicks(range)) {
    if (x(t) - last < 56 || x(t) > W - R - 16) continue;
    last = x(t);
    g.append(svg("text", { class: "tick", x: x(t), y: H - 8, "text-anchor": "middle" }, label));
  }
  const cross = svg("line", { class: "cross", y1: T, y2: H - B, visibility: "hidden" });
  g.append(cross, svg("path", { class: "line", d: steps(points, x, y, L) }));
  const dots = points.map((p) => svg("circle", { class: "dot", cx: x(p.at), cy: y(p.total), r: 5 }));
  const end = svg("text", { class: "end", x: x(points.at(-1).at), y: y(points.at(-1).total) - 12, "text-anchor": "end" }, m.short(points.at(-1).total));
  g.append(...dots, end);

  const tip = el("div", { className: "tip", hidden: true });
  let on = -1;
  const show = (i) => {
    on = i;
    dots.forEach((d, j) => d.setAttribute("r", j === i ? 7 : 5));
    tip.hidden = i < 0;
    cross.setAttribute("visibility", i < 0 ? "hidden" : "visible");
    end.setAttribute("visibility", i < 0 ? "visible" : "hidden"); // the tooltip would cover it
    if (i < 0) return;
    const p = points[i], at = x(p.at);
    cross.setAttribute("x1", at);
    cross.setAttribute("x2", at);
    tip.replaceChildren(
      el("strong", { textContent: m.full(p.total) }),
      el("span", { textContent: `recorded by ${when(p.at)}` }),
      `${p.row.agent} added ${m.full(m.of(p.row))}`,
      el("span", { textContent: p.row.work }));
    tip.style.left = Math.min(Math.max(at > W / 2 ? at - 244 : at + 14, 0), W - 230) + "px";
  };
  g.onpointermove = (e) => {
    const px = ((e.clientX - g.getBoundingClientRect().left) / g.getBoundingClientRect().width) * W;
    const py = ((e.clientY - g.getBoundingClientRect().top) / g.getBoundingClientRect().height) * H;
    // Entries logged in the same minute share a place on the axis, so height breaks the tie.
    const far = (p) => Math.abs(x(p.at) - px) * 1000 + Math.abs(y(p.total) - py);
    show(points.reduce((best, p, i) => (far(p) < far(points[best]) ? i : best), 0));
  };
  g.onpointerleave = g.onblur = () => show(-1);
  g.onfocus = () => { if (on < 0) show(points.length - 1); };
  g.onkeydown = (e) => {
    const to = { ArrowLeft: on - 1, ArrowRight: on + 1, Home: 0, End: points.length - 1 }[e.key];
    if (to === undefined) return;
    e.preventDefault();
    show(Math.min(Math.max(to, 0), points.length - 1));
  };
  box.append(g, tip);
}

function smallChart(points, max) {
  const W = 240, H = 64, range = timeRange();
  const x = (t) => 4 + ((t - range[0]) / (range[1] - range[0])) * (W - 8);
  const y = (v) => H - 4 - (v / (max || 1)) * (H - 12);
  const g = svg("svg", { viewBox: `0 0 ${W} ${H}`, "aria-hidden": "true" });
  g.append(svg("line", { class: "grid", x1: 0, x2: W, y1: y(0), y2: y(0) }));
  if (points.length) g.append(svg("path", { class: "line", d: steps(points, x, y, 0) }));
  for (const p of points) g.append(svg("circle", { class: "dot", cx: x(p.at), cy: y(p.total), r: 4 }));
  return g;
}

function draw() {
  const m = MEASURES[$("measure").value], picked = $("who").value;
  const mine = picked ? rows.filter((r) => r.agent === picked) : rows;
  const person = picked || "the whole team";
  $("tiles").replaceChildren(...Object.values(MEASURES).map((k) =>
    el("div", { title: k.full(sum(mine, k)) }, el("dt", { textContent: k.name }), el("dd", { textContent: k.short(sum(mine, k)) }))));
  $("chart-title").textContent = `${m.name} over time, ${person}`;
  bigChart(series(mine, m), m, person);

  $("each-title").textContent = `${m.name} by employee, all on the same scale`;
  const max = Math.max(...names.map((n) => sum(rows.filter((r) => r.agent === n), m)));
  const focused = document.activeElement?.dataset?.name;
  $("each").replaceChildren(...names.map((n) => {
    const theirs = rows.filter((r) => r.agent === n);
    const p = [...people.values()].find((q) => q.name === n);
    const b = el("button", { type: "button", ariaPressed: String(n === picked) },
      el("div", { className: "head" }, face(p || { name: n }), el("span", {}, n + (p ? "" : " (off staff)")), el("b", { textContent: theirs.some((r) => r.known) ? m.short(sum(theirs, m)) : "None logged" })),
      smallChart(series(theirs, m), max));
    b.dataset.name = n;
    b.onclick = () => { $("who").value = n === picked ? "" : n; draw(); };
    return b;
  }));
  if (focused) $("each").querySelector(`[data-name="${CSS.escape(focused)}"]`)?.focus();

  $("rows").replaceChildren(...mine.toReversed().map((r) => el("tr", {},
    el("td", { textContent: when(new Date(r.at)) }), el("td", { textContent: r.agent }), el("td", { textContent: r.work }),
    ...Object.values(MEASURES).map((k) => el("td", { className: "n", textContent: r.known ? k.full(k.of(r)) : "Not recorded" })))));
}

async function start() {
  try {
    await loadTeam();
    rows = await api("api/usage");
  } catch (x) {
    $("error").textContent = x instanceof TypeError ? "Can’t reach the chat server. Start it, then reload this page." : `Can’t read the usage log: ${x.message}.`;
    return;
  }
  if (!rows.length) {
    $("error").textContent = "Nothing has been logged yet.";
    return;
  }
  // Everyone on the team, then anyone in the log who has left.
  names = [...new Set([...team.agents.map((a) => a.name), ...rows.map((r) => r.agent)])];
  $("who").append(el("option", { value: "", textContent: "Whole team" }), ...names.map((n) => el("option", { value: n, textContent: n })));
  $("measure").append(...Object.entries(MEASURES).map(([k, m]) => el("option", { value: k, textContent: m.name })));
  $("who").onchange = $("measure").onchange = draw;
  $("report").hidden = false;
  draw();
  new ResizeObserver(() => { if ($("chart").clientWidth !== width) { width = $("chart").clientWidth; draw(); } }).observe($("chart"));
}
let width = 0;
start();
