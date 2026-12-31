"use strict";

function card(p) {
  const portrait = el("div", { className: "portrait", textContent: p.name[0], ariaHidden: "true" });
  const img = el("img", { alt: "", src: p.picture, referrerPolicy: "no-referrer" });
  img.onerror = () => img.remove(); // the first letter shows instead
  portrait.append(img);
  const text = el("div", {}, el("h2", { textContent: p.name }), el("p", { className: "title", textContent: p.title }));
  if (p.expertise) text.append(el("p", { className: "about", textContent: p.expertise }));
  if (p.produced) text.append(el("p", { className: "made", textContent: "Work so far: " + p.produced }));
  return el("article", {}, portrait, text);
}

async function start() {
  try {
    await loadTeam();
    const staff = await api("api/staff");
    for (const p of staff) {
      const c = card(p);
      const isOwner = p.id === team.owner.id;
      if (!isOwner) c.append(el("a", { href: "./#review-" + p.id, textContent: `Open ${p.name}’s review` }));
      $(isOwner ? "owner" : "agents").append(c);
    }
  } catch {
    $("error").textContent = "Can’t load the staff list. Check that the chat server is running, then reload this page.";
  }
}
start();
