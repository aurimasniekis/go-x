// Refreshes the live part of the page. Without script, reload by hand.
"use strict";

async function refresh() {
  const live = document.getElementById("live");
  // Not while a control in it has the focus: replacing it would take it away.
  if (live.contains(document.activeElement)) return;
  const response = await fetch("/", { headers: { Accept: "text/html" } });
  if (!response.ok) return;
  // Parsed, not run: the text is the server's own escaped template output.
  const next = new DOMParser().parseFromString(await response.text(), "text/html");
  const replacement = next.getElementById("live");
  if (replacement) live.replaceChildren(...replacement.childNodes);
}

setInterval(() => refresh().catch(() => {}), 2000);
